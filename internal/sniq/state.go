package sniq

// Выученное состояние: адреса на группу с потолком и age-out. Живёт только
// в RAM движка (прецедент probeCache): рестарт mawg - один полный дамп
// восстанавливает, во флеш ничего не пишем. Активный адрес рефрешится в
// дельте демона раз в 5 минут (refresh), его же TTL - сутки: age-out 24ч
// снимает только то, что демон сам забыл (слово владельца 05.12).
//
// Ревалидация (кейс владельца 09.12: выключил namespace cloudflare.com -
// speed.cloudflare.com жил в туннеле): вместе с cidr храним ИМЯ, по
// которому адрес был заматчен, и каждый тик сверяем его с текущими
// правилами группы. Правило выключено/удалено (или группа исчезла) -
// адрес снимается немедленно, не ждём суток: пользователь выключил
// правило - маршрут должен уйти сейчас, а не завтра.

import (
	"sort"
	"sync"
	"time"
)

const (
	MaxPerGroup = 256            // subnet-правил sniq на группу (слово владельца 05.12)
	AgeOut      = 24 * time.Hour // не видели столько - снять
)

type learnedEntry struct {
	name     string // имя, по которому cidr заматчен правилами группы
	lastSeen int64  // unix, из дампа демона на момент матча
}

type Learned struct {
	mu     sync.Mutex
	groups map[string]map[string]learnedEntry // groupID -> cidr -> запись
	clock  func() time.Time
}

func NewLearned() *Learned {
	return &Learned{groups: map[string]map[string]learnedEntry{}, clock: time.Now}
}

// Reset - очистить перед применением полного дампа (эпоха сменилась).
func (l *Learned) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.groups = map[string]map[string]learnedEntry{}
}

// Observe - запись наблюдения; поверх потолка выталкивает самый протухший.
func (l *Learned) Observe(group, cidr, name string, lastSeen int64) {
	if group == "" || cidr == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	addrs, ok := l.groups[group]
	if !ok {
		addrs = map[string]learnedEntry{}
		l.groups[group] = addrs
	}
	if old, ok := addrs[cidr]; ok && old.lastSeen >= lastSeen {
		return // повтор не двигает время назад
	}
	addrs[cidr] = learnedEntry{name: name, lastSeen: lastSeen}
	if len(addrs) > MaxPerGroup {
		var oldest string
		var oldestTS int64
		first := true
		for c, e := range addrs {
			if c == cidr {
				continue
			}
			if first || e.lastSeen < oldestTS {
				oldest, oldestTS, first = c, e.lastSeen, false
			}
		}
		if oldest != "" {
			delete(addrs, oldest)
		}
	}
}

// Expire - снять адреса старше AgeOut; возвращает сколько сняло.
func (l *Learned) Expire() int {
	cut := l.clock().Add(-AgeOut).Unix()
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for g, addrs := range l.groups {
		for c, e := range addrs {
			if e.lastSeen < cut {
				delete(addrs, c)
				n++
			}
		}
		if len(addrs) == 0 {
			delete(l.groups, g)
		}
	}
	return n
}

// Revalidate - сверить выученное с текущими матчерами групп: адрес живёт,
// только пока его имя всё ещё матчится правилами этой группы. Группа из
// карты исчезла (удалена/стала служебной/правила погасли целиком) -
// сносим её адреса. Возвращает сколько сняло.
func (l *Learned) Revalidate(matchers map[string]*Matcher) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for g, addrs := range l.groups {
		m, ok := matchers[g]
		if !ok || m == nil || m.Empty() {
			n += len(addrs)
			delete(l.groups, g)
			continue
		}
		for c, e := range addrs {
			if m.Match(e.name) {
				continue
			}
			delete(addrs, c)
			n++
		}
		if len(addrs) == 0 {
			delete(l.groups, g)
		}
	}
	return n
}

// Snapshot - сортированные cidr по группам (устойчивый diff в синке).
func (l *Learned) Snapshot() map[string][]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string][]string, len(l.groups))
	for g, addrs := range l.groups {
		list := make([]string, 0, len(addrs))
		for c := range addrs {
			list = append(list, c)
		}
		sort.Strings(list)
		out[g] = list
	}
	return out
}

// Counts - адресов на группу для статуса карточки.
func (l *Learned) Counts() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]int, len(l.groups))
	for g, addrs := range l.groups {
		out[g] = len(addrs)
	}
	return out
}

func (l *Learned) Total() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, addrs := range l.groups {
		n += len(addrs)
	}
	return n
}
