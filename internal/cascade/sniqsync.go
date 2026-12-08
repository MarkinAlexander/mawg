package cascade

// Дрейф-синк выученных адресов sniq в группы MagiTrickle (126-док, этап 4):
// пассивный сниффер отдаёт «имя -> адрес», mawg матчит имена против
// доменных правил групп и держит совпавшие адреса как subnet-правила с
// маркером в Name. ipset и цепочки MT не трогаем - только групповой PUT.
// Анти-шумное окно (не чаще раза в 2 минуты) держит вызывающий поллер -
// здесь только идемпотентный дрейф-синк.

import (
	"context"
	"fmt"
	"strings"

	"mawg/internal/magitrickle"
)

// SniqRuleName - маркер auto-правил: всё с этим именем в группе принадлежит
// синку sniq, остальное - руки пользователя и не пересматривается.
const SniqRuleName = "sniq"

// SniqSkipGroup - служебные группы не трогаем (126-док): каскады, путь
// зонного DNS и туннель DNS-каскада живут своей синхронизацией; префиксы
// те же, что в web isServiceGroup (dnszones.go). Поллер rotator тем же
// предикатом отбирает группы для матчинга.
func SniqSkipGroup(name string) bool {
	return strings.HasPrefix(name, serviceGroupPrefix) ||
		strings.HasPrefix(name, "dnszone-") || name == "dns-tunnel"
}

func sniqManaged(r magitrickle.Rule) bool {
	return r.Name == SniqRuleName && r.Type == "subnet"
}

// sniqPlan - что сделать с одной группой: снять эти managed-ключи, добавить
// эти. Пустой план = группа в порядке.
type sniqPlan struct {
	remove map[string]bool
	add    []string
}

// sniqDiff считает план по живым правилам группы: want - сортированные cidr.
// Юзерский subnet с тем же ключом закрывает потребность (дубль не пишем),
// но и не становится managed - пропал из want, юзерское остаётся.
func sniqDiff(rules []magitrickle.Rule, want []string) sniqPlan {
	var p sniqPlan
	managed := map[string]bool{}
	user := map[string]bool{}
	for _, r := range rules {
		if sniqManaged(r) {
			managed[r.Rule] = true
		} else if r.Type == "subnet" {
			user[r.Rule] = true
		}
	}
	wantSet := make(map[string]bool, len(want))
	for _, c := range want {
		wantSet[c] = true
		if !managed[c] && !user[c] {
			p.add = append(p.add, c)
		}
	}
	for c := range managed {
		if !wantSet[c] {
			if p.remove == nil {
				p.remove = map[string]bool{}
			}
			p.remove[c] = true
		}
	}
	return p
}

func (p sniqPlan) empty() bool { return len(p.add) == 0 && len(p.remove) == 0 }

// SyncSniqRules - привести managed-правила всех групп к learned (groupID ->
// сортированные cidr). nil/пусто = снести всё (выключение/удаление sniq).
// Возвращает признак «была запись».
func (m *Manager) SyncSniqRules(ctx context.Context, learned map[string][]string) (bool, error) {
	if m.MT == nil {
		return false, nil
	}
	// быстрый проход по свежему списку: без дрейфа не открываем окно записи
	groups, err := m.MT.GroupsWithRules(ctx)
	if err != nil {
		return false, err
	}
	drift := false
	for _, g := range groups {
		want := learned[g.ID]
		if SniqSkipGroup(g.Name) {
			// служебным managed не положен вовсе - чистим, если завелись
			for _, r := range g.Rules {
				if sniqManaged(r) {
					drift = true
					break
				}
			}
			continue
		}
		if !sniqDiff(g.Rules, want).empty() {
			drift = true
		}
	}
	if !drift {
		return false, nil
	}

	// групповая правка пересобирает цепочки - пишем в защитном окне, как
	// sources/localOnly (гонка с OUTPUT-хуками снята beginMutate'ом)
	m.beginMutate()
	m.reportStuck(m.sweepOutputHooks())
	added, removed := 0, 0
	err = m.retry("sniq", func() error {
		return m.MT.MutateGroups(ctx, func(groups []magitrickle.Group) bool {
			changed := false
			for gi := range groups {
				g := &groups[gi]
				plan := sniqDiff(g.Rules, learned[g.ID])
				if SniqSkipGroup(g.Name) {
					plan = sniqDiff(g.Rules, nil)
				}
				if plan.empty() {
					continue
				}
				kept := make([]magitrickle.Rule, 0, len(g.Rules)+len(plan.add))
				for _, r := range g.Rules {
					if sniqManaged(r) && plan.remove[r.Rule] {
						removed++
						continue
					}
					kept = append(kept, r) // id и юзерские правила сохраняем как есть
				}
				for _, c := range plan.add {
					kept = append(kept, magitrickle.Rule{Type: "subnet", Rule: c, Name: SniqRuleName, Enable: true})
					added++
				}
				g.Rules = kept
				changed = true
			}
			return changed
		})
	})
	m.endMutate()
	if err != nil {
		return false, err
	}
	if added > 0 || removed > 0 {
		m.log("sniq", "sync", fmt.Sprintf("адреса sniq в группах: +%d/-%d", added, removed))
	}
	return true, nil
}
