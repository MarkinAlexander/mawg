package sniq

// Локальный матчер имён против правил группы. Семантика повторяет демон
// форка (models/rule.go IsMatch): domain - равенство, namespace - суффикс
// с точкой, wildcard - * и ?, regex - компилированное. Отличие: у форка
// regexp2 (.NET-синтаксис, lookahead) - stdlib Go такое не компилирует,
// такое правило пропускаем (negative-кэш, чтобы не пытаться каждый тик).

import (
	"regexp"
	"strings"
	"sync"

	"mawg/internal/magitrickle"
)

var (
	reMu    sync.Mutex
	reCache = map[string]*regexp.Regexp{} // удачные и неудачные (nil) компиляции
)

func compileRegex(rule string) *regexp.Regexp {
	reMu.Lock()
	defer reMu.Unlock()
	if re, ok := reCache[rule]; ok {
		return re
	}
	// форк матчит regexp2 IgnoreCase - повторяем флагом
	re, err := regexp.Compile("(?i)" + rule)
	if err != nil {
		re = nil
	}
	reCache[rule] = re
	return re
}

// Matcher - матчер правил одной группы; пустой = имени нечего ловить.
type Matcher struct {
	exact     map[string]bool
	suffixes  []string
	wildcards []string
	regexes   []*regexp.Regexp
	// Skipped - regex-правила вне возможностей stdlib (для журнала)
	Skipped []string
}

// BuildMatcher собирает матчер из правил группы; выключенные (enable=false)
// и subnet-правила не участвуют.
func BuildMatcher(rules []magitrickle.Rule) *Matcher {
	m := &Matcher{exact: map[string]bool{}}
	for _, r := range rules {
		if !r.Enable {
			continue
		}
		v := strings.ToLower(strings.TrimSpace(r.Rule))
		switch r.Type {
		case "domain":
			if v != "" {
				m.exact[v] = true
			}
		case "namespace":
			if v != "" {
				m.suffixes = append(m.suffixes, v)
			}
		case "wildcard":
			if v != "" {
				m.wildcards = append(m.wildcards, v)
			}
		case "regex":
			if v == "" {
				continue
			}
			if re := compileRegex(v); re != nil {
				m.regexes = append(m.regexes, re)
			} else {
				m.Skipped = append(m.Skipped, r.Rule)
			}
		}
	}
	return m
}

// Empty - группе нечего ловить (Matcher всё равно возвращается, чтобы
// донести Skipped до журнала).
func (m *Matcher) Empty() bool {
	return m == nil || (len(m.exact) == 0 && len(m.suffixes) == 0 && len(m.wildcards) == 0 && len(m.regexes) == 0)
}

// Match - подходит ли имя под правила группы; sniq отдаёт имена в нижнем
// регистре, шаблоны приведены там же.
func (m *Matcher) Match(name string) bool {
	if m == nil {
		return false
	}
	n := strings.ToLower(name)
	if m.exact[n] {
		return true
	}
	for _, s := range m.suffixes {
		if n == s || strings.HasSuffix(n, "."+s) {
			return true
		}
	}
	for _, w := range m.wildcards {
		if wildcardMatch(w, n) {
			return true
		}
	}
	for _, re := range m.regexes {
		if re.MatchString(n) {
			return true
		}
	}
	return false
}

// wildcardMatch - порт matchByString из github.com/IGLOU-EU/go-wildcard
// v2.1.0 (этой библиотекой форк MT матчит wildcard-правила): * - любая
// цепочка, ? - один символ с бэктреком, а точка в шаблоне матчит любой
// символ (кверк библиотеки, сохраняем ради одинаковой семантики с демоном).
func wildcardMatch(pattern, s string) bool {
	pi, si := 0, 0
	star, eroteme := -1, -1
	lastStar, lastEroteme := 0, 0
	lastErotemeCluster := byte(0)
	for si < len(s) {
		if pi >= len(pattern) {
			if star != -1 {
				pi = star + 1
				lastStar++
				si = lastStar
				continue
			}
			return false
		}
		switch pattern[pi] {
		case '.':
			// любой символ
		case '?':
			eroteme = pi
			lastEroteme = si
			lastErotemeCluster = s[si]
		case '*':
			star = pi
			lastStar = si
			pi++
			continue
		default:
			if pattern[pi] != s[si] {
				if eroteme != -1 {
					pi = eroteme + 1
					si = lastEroteme
					eroteme = -1
					continue
				}
				if star != -1 {
					pi = star + 1
					lastStar++
					si = lastStar
					continue
				}
				return false
			}
			if eroteme != -1 && lastErotemeCluster != s[si] {
				eroteme = -1
			}
		}
		pi++
		si++
	}
	for pi < len(pattern) {
		if pattern[pi] == '*' {
			pi++
		} else if pattern[pi] == '?' {
			// хвостовые ? могут съесть пустоту (кверк оригинала)
			if si >= len(s) {
				si--
			}
			pi++
		} else {
			break
		}
	}
	return pi == len(pattern)
}
