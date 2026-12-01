package dockerfile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAST(t *testing.T) {
	for _, tc := range []struct {
		name, source, keyword, flag string
		line, nodes                 int
	}{
		{"escaped network", "RUN --mount=type=tmpfs,target=/a\\ --network=none curl x\n", "RUN", "--mount=type=tmpfs,target=/a --network=none", 1, 1},
		{"escaped bind", "RUN --mount=type=bind,target=/a\\ b,from=alpine:latest ls\n", "RUN", "--mount=type=bind,target=/a b,from=alpine:latest", 1, 1},
		{"quoted flag", "RUN --mount=\"type=bind,target=/a b,from=alpine:latest\" ls\n", "RUN", "--mount=type=bind,target=/a b,from=alpine:latest", 1, 1},
		{"split keyword", "RU\\\nN --network=none true\n", "RUN", "--network=none", 1, 1},
		{"lone prefixes", "\\\n\\\nRUN --network=none true\n", "RUN", "--network=none", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := Parse([]byte(tc.source))
			if err != nil {
				t.Fatal(err)
			}
			if len(f.AST.Children) != tc.nodes {
				t.Fatal(f.AST.Dump())
			}
			n := f.AST.Children[0]
			if n.Value != tc.keyword || n.StartLine != tc.line || len(n.Flags) != 1 || n.Flags[0] != tc.flag {
				t.Fatal(f.AST.Dump())
			}
		})
	}
}

func TestDirectives(t *testing.T) {
	for _, prefix := range []string{"", " ", "\t", "\f"} {
		for _, after := range []string{"", " ", "\t", "\f"} {
			t.Run("default_"+fmt.Sprintf("%x_%x", prefix, after), func(t *testing.T) {
				f, err := Parse([]byte(prefix + "#" + after + "EsCaPe=\\\nRUN true\n"))
				if err != nil {
					t.Fatal(err)
				}
				if f.EscapeToken != '\\' || len(f.AST.Children) != 1 {
					t.Fatalf("escape %q AST %s", f.EscapeToken, f.AST.Dump())
				}
			})
			t.Run("whitespace_"+strings.ReplaceAll(prefix+"_"+after, " ", "space"), func(t *testing.T) {
				f, err := Parse([]byte(prefix + "#" + after + "EsCaPe=`\nRUN echo `\n next\nRUN curl x\n"))
				if err != nil {
					t.Fatal(err)
				}
				if f.EscapeToken != '`' || len(f.AST.Children) != 2 || f.AST.Children[1].StartLine != 4 {
					t.Fatalf("escape %q AST %s", f.EscapeToken, f.AST.Dump())
				}
			})
		}
	}
	t.Run("blank terminates", func(t *testing.T) {
		f, err := Parse([]byte("\n# escape=`\nRUN true\n"))
		if err != nil {
			t.Fatal(err)
		}
		if f.EscapeToken != '\\' {
			t.Fatal(f.EscapeToken)
		}
	})
	t.Run("full syntax", func(t *testing.T) {
		s, line, ok := Syntax([]byte("# syntax=x:1.2.3@sha256:abc extra\nFROM scratch\n"))
		if !ok || line != 1 || s != "x:1.2.3@sha256:abc extra" {
			t.Fatalf("%q %d %v", s, line, ok)
		}
	})
}

func TestHeredocs(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"digit quoted", "RUN <<'9\\'\nbody\n9\\\n"},
		{"escaped", "RUN <<\\EOF\nbody\nEOF\n"},
		{"ordinary", "RUN <<EOF\nbody\nEOF\n"},
		{"tabs", "RUN <<-\"EOF\"\n\tbody\n\tEOF\n"},
		{"multiple", "RUN <<ONE <<TWO\none\nONE\ntwo\nTWO\n"},
		{"nested", "ONBUILD RUN <<EOF\nbody\nEOF\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, e := Parse([]byte(tc.body + "RUN curl x\n"))
			if e != nil {
				t.Fatal(e)
			}
			if len(f.AST.Children) != 2 || !HasHeredoc(f.AST.Children[0]) || HasHeredoc(f.AST.Children[1]) || f.AST.Children[1].StartLine != strings.Count(tc.body, "\n")+1 {
				t.Fatal(f.AST.Dump())
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"empty", ""}, {"comment", "# comment\n"}, {"unterminated", "RUN <<EOF\nbody\n"},
		{"nonstring json", "ADD [1,2]\n"}, {"duplicate directive", "# escape=\\\n# escape=\\\nRUN true\n"},
		{"invalid escape", "# escape=x\nRUN true\n"}, {"long line", "RUN " + strings.Repeat("x", 65536) + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if f, e := Parse([]byte(tc.src)); e == nil || f != nil {
				t.Fatalf("got file %v, error %v", f, e)
			}
		})
	}
}

func TestLayout(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		continued bool
	}{
		{"command continuation", "RUN --network=none \\\n true\n", false},
		{"later flag", "RUN \\\n --network=none true\n", true},
		{"lone prefix", "\\\nRUN --network=none true\n", false},
		{"split keyword", "RU\\\nN --network=none true\n", false},
		{"split flag", "RUN --mo\\\nunt=type=tmpfs true\n", false},
		{"glued flag", "RUN --mount=type=tmpfs,target=/a\\\n--network=none curl x\n", false},
		{"single line", "RUN --network=none true\n", false},
		{"heredoc", "RUN <<EOF\nbody\nEOF\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, e := Parse([]byte(tc.src))
			if e != nil {
				t.Fatal(e)
			}
			got, e := f.FlagsContinue(f.AST.Children[0])
			if e != nil || got != tc.continued {
				t.Fatalf("got %v, %v", got, e)
			}
		})
	}
}

func TestLayoutBounds(t *testing.T) {
	// Exact allowances and one beyond. These are admission decisions in the
	// production parser path, including zero-byte calls and rejected attempts.
	for _, tc := range []struct {
		name       string
		node, file work
		size       int
		want       bool
	}{
		{"node calls exact", work{63, 0}, work{63, 0}, 0, true},
		{"node calls beyond", work{64, 0}, work{64, 0}, 0, false},
		{"file calls exact", work{}, work{255, 0}, 0, true},
		{"file calls beyond", work{}, work{256, 0}, 0, false},
		{"node bytes exact", work{0, 262143}, work{0, 262143}, 1, true},
		{"node bytes beyond", work{0, 262144}, work{0, 262144}, 1, false},
		{"file bytes exact", work{}, work{0, 1048575}, 1, true},
		{"file bytes beyond", work{}, work{0, 1048576}, 1, false},
		{"oversized", work{}, work{}, 262145, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node, file := tc.node, tc.file
			got := file.admit(&node, tc.size)
			if got != tc.want {
				t.Fatalf("admit %v want %v", got, tc.want)
			}
			if got {
				tc.node.calls++
				tc.node.bytes += tc.size
				tc.file.calls++
				tc.file.bytes += tc.size
			}
			if node != tc.node || file != tc.file {
				t.Fatalf("accounting node=%+v file=%+v", node, file)
			}
		})
	}
}

func TestLayoutAccounting(t *testing.T) {
	t.Run("node call exhaustion", func(t *testing.T) {
		f, e := Parse([]byte(strings.Repeat("\\\n", 100) + "RUN --network=none true\n"))
		if e != nil {
			t.Fatal(e)
		}
		_, e = f.FlagsContinue(f.AST.Children[0])
		calls, size := f.LayoutWork()
		if e == nil || !strings.Contains(e.Error(), "layout analysis budget exceeded") || calls != 64 || size != 4160 {
			t.Fatalf("%v calls=%d bytes=%d", e, calls, size)
		}
	})
	t.Run("shared file calls", func(t *testing.T) {
		node := strings.Repeat("\\\n", 63) + "RUN --network=none true\n"
		f, e := Parse([]byte(strings.Repeat(node, 5)))
		if e != nil {
			t.Fatal(e)
		}
		for i, n := range f.AST.Children {
			_, e := f.FlagsContinue(n)
			if (e != nil) != (i == 4) {
				t.Fatalf("node %d: %v", i, e)
			}
		}
		calls, size := f.LayoutWork()
		if calls != 256 || size != 4*(4032+126+24) {
			t.Fatalf("calls=%d bytes=%d", calls, size)
		}
	})
	t.Run("byte exhaustion", func(t *testing.T) {
		src := "\\\n" + strings.Repeat("#"+strings.Repeat("a", 60000)+"\n", 5) + "RUN --network=none true\n"
		f, e := Parse([]byte(src))
		if e != nil {
			t.Fatal(e)
		}
		_, e = f.FlagsContinue(f.AST.Children[0])
		calls, size := f.LayoutWork()
		if e == nil || !strings.Contains(e.Error(), "layout analysis budget exceeded") || calls != 3 || size != 180012 {
			t.Fatalf("%v calls=%d bytes=%d", e, calls, size)
		}
	})
	t.Run("shared file bytes", func(t *testing.T) {
		node := "\\\n#" + strings.Repeat("a", 60000) + "\nRUN --network=none true\n"
		f, e := Parse([]byte(strings.Repeat(node, 9) + "RUN \\\n --network=none true\n"))
		if e != nil {
			t.Fatal(e)
		}
		for i, n := range f.AST.Children {
			_, e := f.FlagsContinue(n)
			if (e != nil) != (i >= 8) {
				t.Fatalf("node %d: %v", i, e)
			}
		}
		calls, size := f.LayoutWork()
		if calls != 26 || size != 1020278 {
			t.Fatalf("calls=%d bytes=%d", calls, size)
		}
	})
	t.Run("failed prefix charged", func(t *testing.T) {
		src := "ADD [1]\\\n suffix /dest\n"
		f, e := Parse([]byte(src))
		if e != nil {
			t.Fatal(e)
		}
		_, e = f.FlagsContinue(f.AST.Children[0])
		calls, size := f.LayoutWork()
		if e == nil || !strings.Contains(e.Error(), "cannot parse prefix") || calls != 1 || size != strings.Index(src, "\n")+1 {
			t.Fatalf("%v calls=%d bytes=%d", e, calls, size)
		}
	})
}

func BenchmarkLayoutWork(b *testing.B) {
	inputs := map[string][]byte{}
	for _, path := range []string{"Dockerfile", "images/postfix/Dockerfile", "images/unbound/Dockerfile", "images/olefy/Dockerfile", "images/sogo/Dockerfile"} {
		src, err := os.ReadFile(filepath.Join("../../..", path))
		if err != nil {
			b.Fatal(err)
		}
		inputs[path] = src
	}
	for _, n := range []int{100, 1000, 5000, 10000} {
		inputs[fmt.Sprintf("%d_prefixes", n)] = []byte(strings.Repeat("\\\n", n) + "RUN --network=none true\n")
	}
	for name, src := range inputs {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			var calls, size, findings int
			for b.Loop() {
				f, err := Parse(src)
				if err != nil {
					b.Fatal(err)
				}
				findings = 0
				for _, node := range f.AST.Children {
					if strings.EqualFold(node.Value, "RUN") || strings.EqualFold(node.Value, "COPY") || strings.EqualFold(node.Value, "ADD") {
						continued, err := f.FlagsContinue(node)
						if err != nil || continued {
							findings++
						}
					}
				}
				calls, size = f.LayoutWork()
			}
			b.ReportMetric(float64(calls), "prefix-calls/op")
			b.ReportMetric(float64(size), "prefix-bytes/op")
			b.ReportMetric(float64(findings), "findings/op")
		})
	}
}
