package parser

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPineScriptsAreEntrypoints(t *testing.T) {
	for src, want := range map[string]bool{
		"indicator(\"A\")\n":          true,
		"strategy('B', overlay=true)": true,
		"library(\"C\")\n":            false,
		"// indicator(\"D\")\n":       false,
	} {
		info, err := ParseFile(writeTemp(t, "s.pine", src))
		if err != nil {
			t.Fatal(err)
		}
		if info.IsEntrypoint != want {
			t.Errorf("%q: entrypoint = %v, want %v", src, info.IsEntrypoint, want)
		}
	}
}

func TestPineScriptExtensionAndCRLF(t *testing.T) {
	src := "library(\"L\")\r\nexport type P\r\n    int x\r\nexport f(float a) =>\r\n    a\r\n"
	info, err := ParseContent("lib.PineScript", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if info.Language != "pine" || info.LineCount != 5 || len(info.Exports) != 3 || info.TypeDefs["P"] != "int x" {
		t.Errorf("got %+v", info)
	}
}

// study() is what Pine v4 and earlier call indicator().
func TestPineStudyIsAnIndicator(t *testing.T) {
	info := scanPine("s.pine", []byte("//@version=4\nstudy(title=\"5 EMAs\", overlay=true)\n"))
	if !info.IsEntrypoint || len(info.Exports) != 1 || info.Exports[0] != `study "5 EMAs"` {
		t.Errorf("got %+v", info)
	}
}

func TestPineExportedConstants(t *testing.T) {
	src := "library(\"C\")\nexport const color BULLISH = #2a9d8f\nexport const string URL = \"a=b\"\nconst int HIDDEN = 1\n"
	info := scanPine("c.pine", []byte(src))
	want := `library "C"|const color BULLISH|const string URL`
	if got := strings.Join(info.Exports, "|"); got != want {
		t.Errorf("exports = %q, want %q", got, want)
	}
}

func TestPineMultilineStringsAreNotCode(t *testing.T) {
	src := `// a comment may mention """
help = """
fake(x) =>
it's ( unbalanced
"""
other = '''
type Fake
'''
real(y) =>
    y
`
	info := scanPine("m.pine", []byte(src))
	if got := strings.Join(info.Exports, "|"); got != "real(y)" || info.LineCount != 10 {
		t.Errorf("exports = %q, lines = %d", got, info.LineCount)
	}
}

// Results outlive the scan, so they must not keep source buffers alive.
func TestPineResultsDoNotRetainSource(t *testing.T) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	var keep []*FileInfo
	for i := 0; i < 20; i++ {
		src := "import TradingView/ta/7\ntype Level\n    float price\n" + strings.Repeat("// filler filler\n", 60000)
		keep = append(keep, scanPine("p.pine", []byte(src)))
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if grew := int64(after.HeapAlloc) - int64(before.HeapAlloc); grew > 4<<20 {
		t.Errorf("20 small results retain %d MB", grew>>20)
	}
	runtime.KeepAlive(keep)
}

// A statement that never closes must not be recopied on every line.
func TestPineLongStatementIsLinear(t *testing.T) {
	src := []byte("x = f(\n" + strings.Repeat("  a,\n", 10000))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	scanPine("p.pine", src)
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > uint64(100*len(src)) {
		t.Errorf("scanning %d bytes allocated %d MB", len(src), used>>20)
	}
}

// Older scripts wrap ordinary strings onto indented lines.
func TestPineWrappedStrings(t *testing.T) {
	for name, src := range map[string]string{
		"bracket in wrapped part": "s = \"first\n  second (\"\nreal() => 1\n",
		"quote never closed":      "s = \"oops\nreal() => 1\n",
	} {
		if got := strings.Join(scanPine("w.pine", []byte(src)).Exports, "|"); got != "real()" {
			t.Errorf("%s: exports = %q", name, got)
		}
	}
}

func TestPineScriptTitles(t *testing.T) {
	for src, want := range map[string]string{
		`indicator("""Bands""")`:                      `indicator "Bands"`,
		`indicator(overlay = true, title = "Bands")`:  `indicator "Bands"`,
		`strategy("S", overlay=true)`:                 `strategy "S"`,
		`indicator(shorttitle="B", title='A, (b)')`:   `indicator "A, (b)"`,
		`indicator(overlay=true, shorttitle="Short")`: `indicator`,
		`indicator(f(title="inner"), overlay=true)`:   `indicator`,
		`library(overlay = true, title = "Lib")`:      `library "Lib"`,
	} {
		if got := strings.Join(scanPine("t.pine", []byte(src)).Exports, "|"); got != want {
			t.Errorf("%s: exports = %q, want %q", src, got, want)
		}
	}
}

func TestPineSpaceBeforeParameters(t *testing.T) {
	src := "library(\"L\")\nexport twice (float x) => x * 2\nexport method half (float x) => x / 2\n"
	want := `library "L"|twice(float x)|method half(float x)`
	if got := strings.Join(scanPine("s.pine", []byte(src)).Exports, "|"); got != want {
		t.Errorf("exports = %q, want %q", got, want)
	}
}

func TestPineMalformedImportsAreIgnored(t *testing.T) {
	src := "import owner/Lib/2oops\nimport owner/Lib/2/x\nimport a/B/1\nimport c/D/12 as d // note\n"
	if got := strings.Join(scanPine("i.pine", []byte(src)).Imports, "|"); got != "a/B/1|c/D/12" {
		t.Errorf("imports = %q", got)
	}
}

// The memory gate's estimate is for tree-sitter, which Pine does not use.
func TestPineHasNoTreeSitterParseCost(t *testing.T) {
	for _, name := range []string{"a.pine", "b.PineScript"} {
		if got := parseCost(name, 10<<10); got != 0 {
			t.Errorf("parseCost(%s) = %d, want 0", name, got)
		}
	}
}

// For these inputs a linear scan takes milliseconds and a quadratic
// one many seconds, so the limit is far from both.
func scanPineWithin(t *testing.T, src string) {
	t.Helper()
	start := time.Now()
	scanPine("p.pine", []byte(src))
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("scanning %d bytes took %v", len(src), took)
	}
}

func TestPineUnclosedTripleQuotesAreLinear(t *testing.T) {
	scanPineWithin(t, strings.Repeat("\\\"\"\"\n", 80000))
}

func TestPineEscapedQuotesInDeclarationAreLinear(t *testing.T) {
	scanPineWithin(t, "indicator(\""+strings.Repeat("\\\",", 30000)+")")
}

// A join inside a string must not drop the space before a literal bracket.
func TestPineWrappedStringKeepsSpacing(t *testing.T) {
	got := strings.Join(scanPine("w.pine", []byte("indicator(\"A\n  )B\")\n")).Exports, "|")
	if got != `indicator "A )B"` {
		t.Errorf("exports = %q", got)
	}
}
