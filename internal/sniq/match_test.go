package sniq

import (
	"testing"

	"mawg/internal/magitrickle"
)

func m(rules ...magitrickle.Rule) *Matcher {
	return BuildMatcher(rules)
}

func TestMatchDomainExact(t *testing.T) {
	mm := m(magitrickle.Rule{Type: "domain", Rule: "Example.COM", Enable: true})
	if !mm.Match("example.com") {
		t.Fatal("равенство (регистр правил приводится)")
	}
	if mm.Match("sub.example.com") {
		t.Fatal("domain не покрывает поддомены")
	}
	if mm.Match("notexample.com") {
		t.Fatal("суффикс без точки не равен имени")
	}
}

func TestMatchNamespaceSuffix(t *testing.T) {
	mm := m(magitrickle.Rule{Type: "namespace", Rule: "example.com", Enable: true})
	for _, n := range []string{"example.com", "a.example.com", "deep.b.example.com"} {
		if !mm.Match(n) {
			t.Fatalf("%s должен покрываться", n)
		}
	}
	if mm.Match("badexample.com") {
		t.Fatal("суффикс обязан идти за точкой")
	}
}

func TestMatchWildcard(t *testing.T) {
	mm := m(magitrickle.Rule{Type: "wildcard", Rule: "*.example.com", Enable: true})
	if !mm.Match("a.example.com") {
		t.Fatal("* покрывает цепочку")
	}
	if mm.Match("example.com") {
		t.Fatal("*.example.com голое имя не покрывает (go-wildcard это не glob)")
	}
	if mm.Match("a.example.org") {
		t.Fatal("чужой суффикс не матчится")
	}
	q := m(magitrickle.Rule{Type: "wildcard", Rule: "xe?.example.com", Enable: true})
	if !q.Match("xel.example.com") || q.Match("xell.example.com") {
		t.Fatal("? - ровно один символ")
	}
	// кверк go-wildcard: точка в ШАБЛОНЕ матчит любой символ (не наоборот)
	dot := m(magitrickle.Rule{Type: "wildcard", Rule: "a.b", Enable: true})
	if !dot.Match("axb") || !dot.Match("a.b") {
		t.Fatal("точка в шаблоне - любой символ (как у форка)")
	}
	strict := m(magitrickle.Rule{Type: "wildcard", Rule: "axb", Enable: true})
	if strict.Match("a.b") {
		t.Fatal("буквы матчатся буквально, x != точка")
	}
}

func TestMatchRegex(t *testing.T) {
	mm := m(magitrickle.Rule{Type: "regex", Rule: `^cdn-\d+\.example\.com$`, Enable: true})
	if !mm.Match("cdn-42.example.com") {
		t.Fatal("regex должен матчиться")
	}
	if mm.Match("cdn-x.example.com") {
		t.Fatal("regex не должен пропускать мусор")
	}
	if !mm.Match("CDN-42.EXAMPLE.COM") {
		t.Fatal("форк матчит IgnoreCase")
	}
	// regexp2-специфика (lookahead) - stdlib не компилирует, правило в Skipped
	bad := m(magitrickle.Rule{Type: "regex", Rule: `a(?=b)`, Enable: true})
	if !bad.Empty() {
		t.Fatal("нескомпилированное правило не должно давать рабочий матчер")
	}
	if len(bad.Skipped) != 1 {
		t.Fatalf("Skipped: %v", bad.Skipped)
	}
}

func TestMatchMisc(t *testing.T) {
	if !BuildMatcher(nil).Empty() {
		t.Fatal("без правил матчер пуст")
	}
	if !BuildMatcher([]magitrickle.Rule{{Type: "subnet", Rule: "1.2.3.4/32", Enable: true}}).Empty() {
		t.Fatal("subnet-правила не участвуют")
	}
	if !BuildMatcher([]magitrickle.Rule{{Type: "domain", Rule: "a.com"}}).Empty() {
		t.Fatal("выключенное правило не участвует")
	}
	var nilm *Matcher
	if nilm.Match("x") {
		t.Fatal("nil-матчер не матчит")
	}
}
