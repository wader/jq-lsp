# jq-lsp: $a $_a $_a_b_0
# jq-lsp:$b
# jq-lsp:  $c  $d
# jq-lsp: def $foo: empty;
# jq-lsp: def foo(f): empty;

def f:
    $a,
    $b,
    $c,
    $foo,
    foo(1);
