# jq-lsp: --arg a aaa
#jq-lsp:--arg   a1    aaa
#  jq-lsp:  --arg   a2   aaa
# jq-lsp:  --arg   a_b   aaa
# jq-lsp: --jsonarg b bbb
# jq-lsp: --rawfile c ccc
# jq-lsp: --slurpfile d ddd
# jq-lsp: def $foo: empty;
# jq-lsp: def foo(f): empty;

def f:
    $a,
    $a1,
    $b2,
    $c,
    $d,
    $foo,
    foo(1);
