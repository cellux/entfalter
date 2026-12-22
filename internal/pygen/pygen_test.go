package pygen

import (
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/compiler"
	"github.com/nooga/let-go/pkg/vm"
)

func readOne(t *testing.T, src string) vm.Value {
	t.Helper()
	r := compiler.NewLispReader(strings.NewReader(src), "test")
	v, err := r.Read()
	if err != nil {
		t.Fatalf("read %q: %v", src, err)
	}
	return v
}

func transpile(t *testing.T, src string) string {
	t.Helper()
	out, err := TranspileForms(readOne(t, src))
	if err != nil {
		t.Fatalf("transpile %q: %v", src, err)
	}
	return out
}

func transpileErr(t *testing.T, src string) error {
	t.Helper()
	_, err := TranspileForms(readOne(t, src))
	if err == nil {
		t.Fatalf("transpile %q: expected an error", src)
	}
	return err
}

func TestInit(t *testing.T) {
	if err := InitErr(); err != nil {
		t.Fatal(err)
	}
	if Namespace() == nil {
		t.Fatal("namespace nil")
	}
}

func TestTranspileBasics(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"function", `((def helper [x] (return (* x 2)))
		    (def main [] (print (helper 21))))`,
			"def helper(x):\n    return x * 2\n\ndef main():\n    print(helper(21))\n"},
		{"rename hyphens", `((def incr [x] (return (+ x 1))))`, "def incr(x):\n    return x + 1\n"},
		{"empty body pass", `((def noop [] ))`, "def noop():\n    pass\n"},
		{"floor division", `((def f [x] (return (// x 2))))`, "def f(x):\n    return x // 2\n"},
		{"floor augassign", `((def f [x] (update! x // 2) (return x)))`, "def f(x):\n    x //= 2\n    return x\n"},
		{"tuple assign", `((def f [] (assign! [a b] (py-tuple 1 2)) (return (py-tuple a b))))`,
			"def f():\n    a, b = (1, 2)\n    return (a, b)\n"},
		{"nested tuple assign", `((def f [] (assign! [a [b c]] (py-tuple 1 (py-tuple 2 3))) (return a)))`,
			"def f():\n    a, (b, c) = (1, (2, 3))\n    return a\n"},
		{"for tuple target", `((def f [xs] (for [k v] xs (print k v))))`,
			"def f(xs):\n    for k, v in xs:\n        print(k, v)\n"},
		{"bytes vector", `((def f [] (return (py-bytes [0 32 255]))))`, "def f():\n    return b\"\\x00 \\xff\"\n"},
		{"bytes string", `((def f [] (return (py-bytes "CD001"))))`, "def f():\n    return b\"CD001\"\n"},
		{"bare return", `((def f [] (return)))`, "def f():\n    return\n"},
		{"return nil", `((def f [] (return nil)))`, "def f():\n    return None\n"},
		{"if else", `((def f [x] (if (> x 0) [(return "p")] [(return "n")])))`,
			"def f(x):\n    if x > 0:\n        return \"p\"\n    else:\n        return \"n\"\n"},
		{"while", `((def f [n] (while (> n 0) (update! n - 1))))`,
			"def f(n):\n    while n > 0:\n        n -= 1\n"},
		{"for else", `((def f [xs] (for x xs (print x) (else (print "done")))))`,
			"def f(xs):\n    for x in xs:\n        print(x)\n    else:\n        print(\"done\")\n"},
		{"try finally", `((def f [] (try (print "a") (except [ValueError] (print "v")) (finally (print "f")))))`,
			"def f():\n    try:\n        print(\"a\")\n    except ValueError:\n        print(\"v\")\n    finally:\n        print(\"f\")\n"},
		{"bare except", `((def f [] (try (print "a") (except [] (pass)))))`,
			"def f():\n    try:\n        print(\"a\")\n    except:\n        pass\n"},
		{"with", `((def f [p] (with [(open p) g] (print g))))`,
			"def f(p):\n    with open(p) as g:\n        print(g)\n"},
		{"list comp", `((def f [xs] (return [(* x 2) :for [x xs] :if (> x 0)])))`,
			"def f(xs):\n    return [x * 2 for x in xs if x > 0]\n"},
		{"dict comp", `((def f [xs] (return (dict-comp x (* x 2) :for [x xs]))))`,
			"def f(xs):\n    return {x: x * 2 for x in xs}\n"},
		{"set comp", `((def f [xs] (return (set-comp x :for [x xs]))))`,
			"def f(xs):\n    return {x for x in xs}\n"},
		{"gen exp", `((def f [xs] (return (gen-comp x :for [x xs]))))`,
			"def f(xs):\n    return (x for x in xs)\n"},
		{"match", `((def f [x] (match x (case 1 (return "one")) (case _ (return "other")))))`,
			"def f(x):\n    match x:\n        case 1:\n            return \"one\"\n        case _:\n            return \"other\"\n"},
		{"lambda", `((def f [] (return (lambda [x] (* x 2)))))`,
			"def f():\n    return lambda x: x * 2\n"},
		{"precedence arith", `((def f [a b c] (return (+ (* a b) c))))`,
			"def f(a, b, c):\n    return a * b + c\n"},
		{"precedence parens", `((def f [a b c] (return (* (+ a b) c))))`,
			"def f(a, b, c):\n    return (a + b) * c\n"},
		{"attribute and subscript", `((def f [d i] (return (py-at d.data i))))`,
			"def f(d, i):\n    return d.data[i]\n"},
		{"slice", `((def f [a] (return (py-slice a 1 3))))`, "def f(a):\n    return a[1:3]\n"},
		{"slice assignment", `((def f [a] (assign! (py-slice a 0 2) [9 9]) (return a)))`,
			"def f(a):\n    a[0:2] = [9, 9]\n    return a\n"},
		{"dict literal", `((def f [] (return {"a" 1 "b" 2})))`, "def f():\n    return {\"a\": 1, \"b\": 2}\n"},
		{"set literal", `((def f [] (return #{1})))`, "def f():\n    return {1}\n"},
		{"empty set", `((def f [] (return #{})))`, "def f():\n    return set()\n"},
		{"tuple literals", `((def f [] (return [(py-tuple) (py-tuple 1) (py-tuple 1 2)])))`,
			"def f():\n    return [(), (1,), (1, 2)]\n"},
		{"boolop", `((def f [a b] (return (and a b))))`, "def f(a, b):\n    return a and b\n"},
		{"not", `((def f [a] (return (not a))))`, "def f(a):\n    return not a\n"},
		{"in", `((def f [a b] (return (in a b))))`, "def f(a, b):\n    return a in b\n"},
		{"is None", `((def f [a] (return (is a nil))))`, "def f(a):\n    return a is None\n"},
		{"py-compare", `((def f [a b] (return (py-compare 0 < a < b))))`,
			"def f(a, b):\n    return 0 < a < b\n"},
		{"ternary", `((def f [a] (return (if-else a "y" "n"))))`,
			"def f(a):\n    return \"y\" if a else \"n\"\n"},
		{"format", `((def f [a] (return (% "%s-%s" (py-tuple a a)))))`,
			"def f(a):\n    return \"%s-%s\" % (a, a)\n"},
		{"starred call", `((def f [xs] (return (print *xs))))`,
			"def f(xs):\n    return print(*xs)\n"},
		{"kwargs call", `((def f [] (return (g :a 1 :b 2))))`,
			"def f():\n    return g(a=1, b=2)\n"},
		{"**kwargs call", `((def f [kw] (return (g **kw))))`,
			"def f(kw):\n    return g(**kw)\n"},
		{"async def", `((async-def fetch [x] (return (await (call x)))))`,
			"async def fetch(x):\n    return await call(x)\n"},
		{"yield", `((def gen [xs] (for x xs (yield x))))`,
			"def gen(xs):\n    for x in xs:\n        yield x\n"},
		{"imports", `((import os) (from os import path))`,
			"import os\nfrom os import path\n"},
		{"raise", `((def f [] (raise (ValueError "boom"))))`,
			"def f():\n    raise ValueError(\"boom\")\n"},
		{"bare raise", `((def f [] (try (g) (except [Exception] (raise)))))`,
			"def f():\n    try:\n        g()\n    except Exception:\n        raise\n"},
		{"assert", `((def f [x] (assert (> x 0) "positive")))`,
			"def f(x):\n    assert x > 0, \"positive\"\n"},
		{"del", `((def f [] (assign! x 1) (del x)))`,
			"def f():\n    x = 1\n    del x\n"},
		{"class", `((class Foo [Base] (def method [self] (return 1))))`,
			"class Foo(Base):\n    def method(self):\n        return 1\n"},
		{"nul string", `((def f [s] (return ((. s replace) "\u0000" " "))))`,
			"def f(s):\n    return s.replace(\"\\u0000\", \" \")\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := transpile(t, c.src); got != c.want {
				t.Errorf("src %s\n got %q\nwant %q", c.src, got, c.want)
			}
		})
	}
}

func TestTranspileParams(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"defaults", `((def f [a [b 2]] (return (+ a b))))`, "def f(a, b=2):\n    return a + b\n"},
		{"varargs", `((def f [a *rest] (return rest)))`, "def f(a, *rest):\n    return rest\n"},
		{"kwargs", `((def f [**kw] (return kw)))`, "def f(**kw):\n    return kw\n"},
		{"kwonly", `((def f [a * b c] (return b)))`, "def f(a, *, b, c):\n    return b\n"},
		{"posonly", `((def f [a b / c] (return c)))`, "def f(a, b, /, c):\n    return c\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := transpile(t, c.src); got != c.want {
				t.Errorf("src %s\n got %q\nwant %q", c.src, got, c.want)
			}
		})
	}
}

func TestTranspileRejects(t *testing.T) {
	t.Run("bad binop", func(t *testing.T) { transpileErr(t, `((def f [] (return (% 1 2 3))))`) })
	t.Run("too many arith args", func(t *testing.T) { transpileErr(t, `((def f [] (return (+ 1 2 3))))`) })
	t.Run("module level return", func(t *testing.T) { transpileErr(t, `((return 1))`) })
	t.Run("single function form", func(t *testing.T) { transpileErr(t, `(def f [x] (return x))`) })
}

func TestEmitModuleEmpty(t *testing.T) {
	if got := transpile(t, `()`); got != "" {
		t.Fatalf("empty module = %q, want empty", got)
	}
}

func TestTranspileDeterministic(t *testing.T) {
	src := `((def f [x] (return (* x 2))))`
	first := transpile(t, src)
	for i := 0; i < 10; i++ {
		if got := transpile(t, src); got != first {
			t.Fatalf("iteration %d differs: %q vs %q", i, got, first)
		}
	}
}

func TestConcurrentTranspile(t *testing.T) {
	src := `((def f [x] (return (* x 2))) (def g [] (return (f 21))))`
	var first string
	done := make(chan string, 8)
	for i := 0; i < 8; i++ {
		go func() { done <- transpile(t, src) }()
	}
	for i := 0; i < 8; i++ {
		got := <-done
		if first == "" {
			first = got
		} else if got != first {
			t.Fatalf("concurrent output differs: %q vs %q", got, first)
		}
	}
}

func TestSetLiteralFromReader(t *testing.T) {
	// let-go's reader expands #{...} to (hash-set ...) (with reversed element
	// order); the parser must still produce a Python set literal.
	got := transpile(t, `((def f [] (return #{1})))`)
	if got != "def f():\n    return {1}\n" {
		t.Fatalf("got %q", got)
	}
}
