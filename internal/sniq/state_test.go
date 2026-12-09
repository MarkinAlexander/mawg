package sniq

import (
	"fmt"
	"testing"
	"time"

	"mawg/internal/magitrickle"
)

func TestLearnedCeiling(t *testing.T) {
	l := NewLearned()
	for i := 0; i < MaxPerGroup+10; i++ {
		l.Observe("g1", fmt.Sprintf("10.0.%d.%d/32", i/256, i%256), "x.example.com", int64(i))
	}
	if n := l.Total(); n != MaxPerGroup {
		t.Fatalf("потолок: %d, хотим %d", n, MaxPerGroup)
	}
	// вытеснены самые старые: ts=0..9 (10.0.0.0 .. 10.0.0.9) ушли
	snap := l.Snapshot()["g1"]
	if has(snap, "10.0.0.0/32") || has(snap, "10.0.0.9/32") {
		t.Fatal("старейшая десятка должна быть вытеснена")
	}
	if !has(snap, "10.0.0.10/32") {
		t.Fatal("ts=10 остаётся на границе")
	}
}

func has(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func TestLearnedAgeOut(t *testing.T) {
	l := NewLearned()
	base := time.Unix(1_700_000_000, 0)
	l.clock = func() time.Time { return base }
	l.Observe("g", "1.1.1.1/32", "stale.example.com", base.Add(-2*AgeOut).Unix())  // протух
	l.Observe("g", "2.2.2.2/32", "live.example.com", base.Add(-time.Hour).Unix()) // живой
	if n := l.Expire(); n != 1 {
		t.Fatalf("expire: %d", n)
	}
	snap := l.Snapshot()
	if has(snap["g"], "1.1.1.1/32") || !has(snap["g"], "2.2.2.2/32") {
		t.Fatalf("age-out: %v", snap)
	}
	// пустая группа убирается целиком
	l.Observe("solo", "3.3.3.3/32", "solo.example.com", base.Add(-2*AgeOut).Unix())
	l.Expire()
	if _, ok := l.Snapshot()["solo"]; ok {
		t.Fatal("пустая группа должна исчезнуть")
	}
}

func TestLearnedNoBackwardsAndReset(t *testing.T) {
	l := NewLearned()
	l.Observe("g", "1.1.1.1/32", "a.example.com", 100)
	l.Observe("g", "1.1.1.1/32", "a.example.com", 50) // назад время не двигаем
	l.Observe("", "9.9.9.9/32", "x", 1)
	l.Observe("g", "", "x", 1)
	if l.Total() != 1 {
		t.Fatalf("total: %d", l.Total())
	}
	l.Reset()
	if l.Total() != 0 || len(l.Snapshot()) != 0 {
		t.Fatal("reset должен очищать")
	}
	// counts по группам
	l.Observe("a", "1.1.1.1/32", "a.example.com", 1)
	l.Observe("b", "2.2.2.2/32", "b.example.com", 1)
	l.Observe("b", "3.3.3.3/32", "c.example.com", 1)
	c := l.Counts()
	if c["a"] != 1 || c["b"] != 2 {
		t.Fatalf("counts: %v", c)
	}
	// snapshot отсортирован
	s := l.Snapshot()["b"]
	if s[0] != "2.2.2.2/32" || s[1] != "3.3.3.3/32" {
		t.Fatalf("sort: %v", s)
	}
}

// Ревалидация (кейс владельца 09.12): адрес живёт, только пока его имя
// матчится живыми правилами группы. Правило выключили - адрес снимается
// немедленно, а не суточным age-out; исчезнувшая группа сносит свои адреса.
func TestLearnedRevalidate(t *testing.T) {
	l := NewLearned()
	l.Observe("g", "1.1.1.1/32", "speed.cloudflare.com", 100)
	l.Observe("g", "2.2.2.2/32", "api.example.com", 100)
	l.Observe("gone", "3.3.3.3/32", "any.example.com", 100)

	enabled := BuildMatcher([]magitrickle.Rule{
		{Type: "namespace", Rule: "example.com", Enable: true},
		{Type: "namespace", Rule: "cloudflare.com", Enable: true},
	})
	if n := l.Revalidate(map[string]*Matcher{"g": enabled}); n != 1 {
		t.Fatalf("ревалидация при живых правилах сняла %d, хотим 1 (группа gone)", n)
	}
	snap := l.Snapshot()
	if !has(snap["g"], "1.1.1.1/32") || !has(snap["g"], "2.2.2.2/32") {
		t.Fatalf("живые правила должны держать адреса: %v", snap)
	}

	// cloudflare.com выключили - его адрес больше не обслуживается
	disabled := BuildMatcher([]magitrickle.Rule{
		{Type: "namespace", Rule: "example.com", Enable: true},
		{Type: "namespace", Rule: "cloudflare.com", Enable: false},
	})
	if n := l.Revalidate(map[string]*Matcher{"g": disabled}); n != 1 {
		t.Fatalf("выключенное правило должно снять адрес, снято %d", n)
	}
	snap = l.Snapshot()
	if has(snap["g"], "1.1.1.1/32") {
		t.Fatalf("адрес выключенного правила должен уйти: %v", snap)
	}
	if !has(snap["g"], "2.2.2.2/32") {
		t.Fatalf("адрес живого правила должен остаться: %v", snap)
	}

	// группа исчезла из карты матчеров - сносим всё
	if n := l.Revalidate(map[string]*Matcher{}); n != 1 {
		t.Fatalf("исчезнувшая группа: снято %d, хотим 1", n)
	}
	if len(l.Snapshot()) != 0 {
		t.Fatalf("выученное должно опустеть: %v", l.Snapshot())
	}
}
