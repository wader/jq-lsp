package lsp

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/url"
	"runtime"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/itchyny/gojq"
	"github.com/wader/jq-lsp/gojqparser"
)

//go:embed builtin_env.jq
//go:embed docs.jq
//go:embed lsp.jq
var lspFS embed.FS

type loadModule struct {
	init func() ([]*gojq.Query, error)
	load func(name string) (*gojq.Query, error)
}

func (l loadModule) LoadInitModules() ([]*gojq.Query, error)     { return l.init() }
func (l loadModule) LoadModule(name string) (*gojq.Query, error) { return l.load(name) }

type Env struct {
	Version  string
	ReadFile func(string) ([]byte, error)
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Args     []string
	Environ  []string
}

type interp struct {
	env Env
}

type parseError struct {
	err    error
	offset int
}

func (ce parseError) Value() any {
	return map[string]any{
		"error":  ce.err.Error(),
		"offset": ce.offset,
	}
}

func (ee parseError) Error() string {
	return fmt.Sprintf("%d: %s", ee.offset, ee.err.Error())
}

func queryErrorPosition(v error) int {
	if pe, ok := v.(*gojqparser.ParseError); ok { //nolint:errorlint
		return pe.Offset
	}
	return 0
}

func mapFn[F any, T any](fs []F, fn func(F) T) []T {
	ts := make([]T, 0, len(fs))
	for _, e := range fs {
		ts = append(ts, fn(e))
	}
	return ts
}

func reduceFn[F any, T any](fs []F, v T, fn func(T, F) T) T {
	for _, e := range fs {
		v = fn(v, e)
	}
	return v
}

// returns any instead of []int as it's only used
func utf16LineLens(c any) any {
	s, err := toString(c)
	if err != nil {
		return err
	}

	var lineLens []any
	lineLen := 0
	for _, r := range s {
		cu := utf16.RuneLen(r)
		lineLen += cu

		if r == '\n' {
			lineLens = append(lineLens, lineLen)
			lineLen = 0
		}
	}
	if lineLen > 0 {
		lineLens = append(lineLens, lineLen)
	}

	return lineLens
}

func Run(env Env) (int, error) {
	i := &interp{
		env: env,
	}

	var state any = map[string]any{
		"args": mapFn(env.Args, func(s string) any { return s }),
		"env": reduceFn(env.Environ, map[string]any{}, func(m map[string]any, s string) map[string]any {
			k, v, _ := strings.Cut(s, "=")
			m[k] = v
			return m
		}),
		"config": map[string]any{
			"name":    "jq-lsp",
			"version": env.Version,
		},
	}

	gc, err := i.Compile("main")
	if err != nil {
		return 1, err
	}

	iter := gc.RunWithContext(context.Background(), state)
	for {
		v, ok := iter.Next()
		if !ok {
			break
		}

		switch v := v.(type) {
		case *gojq.HaltError:
			if v := v.Value(); v != nil {
				jd := json.NewEncoder(env.Stderr)
				_ = jd.Encode(v)
			}
			return v.ExitCode(), nil
		case error:
			if ve, ok := v.(gojq.ValueError); ok {
				if vev, ok := ve.Value().(string); ok && vev == "EOF" {
					// TODO: currently assume any EOF error means normal exit
					return 0, nil
				}
			}
			return 1, v
		case [2]any:
			fmt.Fprintln(env.Stderr, v[:]...)
		default:
			jd := json.NewEncoder(env.Stdout)
			jd.SetIndent("", "  ")
			_ = jd.Encode(v)
		}
	}

	return 0, nil
}

func (i *interp) Compile(src string) (*gojq.Code, error) {
	gq, err := gojq.Parse(src)
	if err != nil {
		return nil, err
	}

	var compilerOpts []gojq.CompilerOption
	compilerOpts = append(compilerOpts, gojq.WithEnvironLoader(func() []string { return i.env.Environ }))
	compilerOpts = append(compilerOpts, gojq.WithModuleLoader(loadModule{
		init: func() ([]*gojq.Query, error) {
			gq, err := gojq.Parse(`include "lsp";`)
			if err != nil {
				return nil, err
			}
			return []*gojq.Query{gq}, nil
		},
		load: func(name string) (*gojq.Query, error) {
			f, err := lspFS.Open(name + ".jq")
			if err != nil {
				return nil, err
			}
			defer f.Close()
			b, err := io.ReadAll(f)
			if err != nil {
				return nil, err
			}
			gq, err := gojq.Parse(string(b))
			if err != nil {
				return nil, err
			}
			return gq, nil
		},
	}))

	compilerOpts = append(compilerOpts, gojq.WithFunction("readfile", 0, 0, i.readFile))
	compilerOpts = append(compilerOpts, gojq.WithFunction("file_uri_to_local", 0, 0, fileURIToLocal))
	compilerOpts = append(compilerOpts, gojq.WithFunction("stdin", 0, 1, i.stdin))
	compilerOpts = append(compilerOpts, gojq.WithIterFunction("stdout", 0, 0, i.stdout))
	compilerOpts = append(compilerOpts, gojq.WithIterFunction("stderr", 0, 0, i.stderr))
	compilerOpts = append(compilerOpts, gojq.WithIterFunction("stdlog", 0, 0, i.stdlog))
	compilerOpts = append(compilerOpts, gojq.WithFunction("query_fromstring", 0, 0, i.queryFromString))
	compilerOpts = append(compilerOpts, gojq.WithFunction("query_tostring", 0, 0, i.queryToString))
	compilerOpts = append(compilerOpts, gojq.WithFunction("utf16_line_lens", 0, 0, i.utf16LineLens))
	compilerOpts = append(compilerOpts, gojq.WithIterFunction("eval", 1, 1, i.eval))

	gc, err := gojq.Compile(gq, compilerOpts...)
	if err != nil {
		return nil, err
	}

	return gc, nil
}

func fileURIToPath(rawURI, goos string) (string, error) {
	u, err := url.Parse(rawURI)
	if err != nil {
		return "", err
	}
	if u.Scheme != "file" {
		return "", fmt.Errorf("unsupported URI scheme %q", u.Scheme)
	}

	path, err := url.PathUnescape(u.EscapedPath())
	if err != nil {
		return "", err
	}

	if goos == "windows" {
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			path = "//" + u.Host + path
		} else if len(path) >= 3 && path[0] == '/' && path[2] == ':' &&
			((path[1] >= 'a' && path[1] <= 'z') || (path[1] >= 'A' && path[1] <= 'Z')) {
			path = path[1:]
		}
		return strings.ReplaceAll(path, "/", `\`), nil
	}

	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		path = "//" + u.Host + path
	}
	return path, nil
}

func fileURIToLocal(c any, _ []any) any {
	rawURI, err := toString(c)
	if err != nil {
		return err
	}
	path, err := fileURIToPath(rawURI, runtime.GOOS)
	if err != nil {
		return err
	}
	return path
}

func (i *interp) readFile(c any, a []any) any {
	path, err := toString(c)
	if err != nil {
		return err
	}
	b, err := i.env.ReadFile(path)
	if err != nil {
		return err
	}
	return string(b)
}

func (i *interp) stdin(_ any, a []any) any {
	var n int
	if len(a) >= 1 {
		var err error
		n, err = toInt(a[0])
		if err != nil {
			return err
		}
	}

	if n == 0 {
		b := &bytes.Buffer{}
		if _, err := io.Copy(b, i.env.Stdin); err != nil {
			return err
		}
		return b.String()
	}
	b := make([]byte, n)

	_, err := io.ReadFull(i.env.Stdin, b)
	if err != nil {
		return err
	}

	return string(b)
}

func (i *interp) stdout(c any, a []any) gojq.Iter {
	if _, err := fmt.Fprint(i.env.Stdout, c); err != nil {
		return gojq.NewIter(err)
	}
	return gojq.NewIter[any]()
}

func (i *interp) stderr(c any, a []any) gojq.Iter {
	if _, err := fmt.Fprint(i.env.Stderr, c); err != nil {
		return gojq.NewIter(err)
	}
	return gojq.NewIter[any]()
}

func (i *interp) stdlog(c any, a []any) gojq.Iter {
	log.Println(c)
	return gojq.NewIter[any]()
}

func utf16Pos(s string, o int) int {
	p := 0
	for _, r := range s {
		o -= utf8.RuneLen(r)
		p += utf16.RuneLen(r)
		if o <= 0 {
			break
		}
	}

	return p
}

func parseCommentFuncDefs(payload string, baseOffset int) []any {
	q, err := gojqparser.Parse(payload)
	if err != nil || len(q.FuncDefs) == 0 {
		return nil
	}
	// adjust start/stop from where the comment it
	for _, fd := range q.FuncDefs {
		gojqparser.Walk(fd, func(t *gojqparser.Token) {
			t.Start += baseOffset
			t.Stop += baseOffset
		})
	}
	b, err := json.Marshal(q.FuncDefs)
	if err != nil {
		return nil
	}
	var fdefs []any
	if err := json.Unmarshal(b, &fdefs); err != nil {
		return nil
	}
	return fdefs
}

func extractCommentFuncDefs(s string) []any {
	var defs []any
	for i := 0; i < len(s); {
		// skip string literals so '#' inside strings is not treated as a comment.
		if s[i] == '"' {
			i++
			for i < len(s) {
				if s[i] == '\\' {
					i++
					if i < len(s) {
						i++
					}
					continue
				}
				if s[i] == '"' {
					i++
					break
				}
				i++
			}
			continue
		}
		if s[i] == '#' {
			rest := s[i+1:]
			j := len(rest) - len(strings.TrimLeft(rest, " \t"))
			const prefix = "jq-lsp:"
			if strings.HasPrefix(rest[j:], prefix) {
				payload := rest[j+len(prefix):]
				if k := strings.IndexAny(payload, "\n\r"); k >= 0 {
					payload = payload[:k]
				}
				if strings.TrimSpace(payload) != "" {
					baseOffset := i + 1 + j + len(prefix)
					defs = append(defs, parseCommentFuncDefs(payload, baseOffset)...)
				}
				i += 1 + j + len(prefix) + len(payload)
				continue
			}
			if nl := strings.IndexByte(s[i:], '\n'); nl >= 0 {
				i += nl
			} else {
				i = len(s)
			}
			continue
		}
		i++
	}
	return defs
}

func (i *interp) queryFromString(c any, a []any) any {
	s, err := toString(c)
	if err != nil {
		return err
	}
	q, err := gojqparser.Parse(s)
	if err != nil {
		offset := queryErrorPosition(err)
		return parseError{
			err:    err,
			offset: utf16Pos(s, offset),
		}
	}

	b, err := json.Marshal(q)
	if err != nil {
		return err
	}

	var query any
	if err := json.Unmarshal(b, &query); err != nil {
		return err
	}

	if m, ok := query.(map[string]any); ok {
		if defs := extractCommentFuncDefs(s); len(defs) > 0 {
			m["jqlsp_directive_func_defs"] = defs
		}
	}

	return map[string]any{
		"query":     query,
		"line_lens": utf16LineLens(s),
	}
}

func (i *interp) queryToString(c any, a []any) any {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}

	var q gojqparser.Query
	if err := json.Unmarshal(b, &q); err != nil {
		return err
	}

	return q.String()
}

func (i *interp) utf16LineLens(c any, a []any) any {
	s, err := toString(c)
	if err != nil {
		return err
	}
	return utf16LineLens(s)
}

func (i *interp) eval(c any, a []any) gojq.Iter {
	expr, ok := a[0].(string)
	if !ok {
		return gojq.NewIter(fmt.Errorf("expr can't be a string"))
	}

	gc, err := i.Compile(expr)
	if err != nil {
		return gojq.NewIter(fmt.Errorf("expr: %s", err))
	}

	return gc.Run(nil)
}

func toString(v any) (string, error) {
	switch v := v.(type) {
	case string:
		return v, nil
	default:
		return "", fmt.Errorf("value can't be a string")
	}
}

func toInt(v any) (int, error) {
	// TODO: other types
	switch v := v.(type) {
	case int:
		return v, nil
	default:
		return 0, fmt.Errorf("value can't be a int")
	}
}
