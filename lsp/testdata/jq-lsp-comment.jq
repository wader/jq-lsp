# jq-lsp: --arg a aaa
# jq-lsp: --jsonarg b bbb
# jq-lsp: --rawfile c ccc
# jq-lsp: --slurpfile d ddd
# jq-lsp: def $foo: empty;
# jq-lsp: def foo(f): empty;

def f:
    $a,
    $b,
    $c,
    $d,
    $foo,
    foo(1);
