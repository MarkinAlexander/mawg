package web

// Тесты IP Override (§14 ТЗ): разбор импорта sing-box и хендлеры
// правил пула (сохранение, конфликты источников между пулами).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/rotator"
	"mawg/internal/store"
)

func decodeRaw(t *testing.T, body string) []map[string]json.RawMessage {
	t.Helper()
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParseSingboxRules(t *testing.T) {
	ok := `[{"ip_cidr":["149.154.175.100/32"],"action":"route-options","override_address":"2001:b28:f23d:f003::a"}]`
	rules, err := parseSingboxRules(decodeRaw(t, ok))
	if err != nil || len(rules) != 1 || rules[0].Target != "2001:b28:f23d:f003::a" {
		t.Fatalf("валидное правило: %v %v", rules, err)
	}

	bad := map[string]string{
		"неподдерживаемый параметр": `[{"ip_cidr":["1.2.3.4/32"],"override_address":"::1","strategy":"round-robin"}]`,
		"чужое действие":            `[{"ip_cidr":["1.2.3.4/32"],"action":"route","override_address":"::1"}]`,
		"пустой ip_cidr":            `[{"ip_cidr":[],"override_address":"::1"}]`,
		"нет цели":                 `[{"ip_cidr":["1.2.3.4/32"]}]`,
	}
	for name, body := range bad {
		if _, err := parseSingboxRules(decodeRaw(t, body)); err == nil {
			t.Errorf("%s: ошибка не возвращена", name)
		}
	}
	if _, err := parseSingboxRules(nil); err == nil {
		t.Error("пустой список: ошибка не возвращена")
	}
}

func TestOverrideEndpoints(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	srv := New(st, e, fb, nil, "test", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	for _, name := range []string{"tg", "other"} {
		if code, _ := postJSONBody(t, ts, "/api/v1/pools", `{"name":"`+name+`","fallback":"direct"}`); code != http.StatusOK {
			t.Fatalf("создание пула %s: %d", name, code)
		}
	}

	// сохранение правил пула
	body := `{"enabled":true,"rules":[{"sources":["149.154.167.151/32"],"target":"2001:67c:4e8:f002::b"}]}`
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/pools/tg/override", strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT override: %d", resp.StatusCode)
	}

	// чтение: правило на месте, включено
	gresp, err := http.Get(ts.URL + "/api/v1/pools/tg/override")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Enabled bool             `json:"enabled"`
		Rules   []store.OverrideRule `json:"rules"`
	}
	json.NewDecoder(gresp.Body).Decode(&got)
	gresp.Body.Close()
	if !got.Enabled || len(got.Rules) != 1 || got.Rules[0].Target != "2001:67c:4e8:f002::b" {
		t.Fatalf("GET override: %+v", got)
	}

	// конфликт источников: тот же источник во втором пуле отклоняется
	conflict := `{"enabled":true,"rules":[{"sources":["149.154.167.151/32"],"target":"2001:67c:4e8:f002::b"}]}`
	creq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/pools/other/override", strings.NewReader(conflict))
	cresp, err := http.DefaultClient.Do(creq)
	if err != nil {
		t.Fatal(err)
	}
	cresp.Body.Close()
	if cresp.StatusCode != http.StatusBadRequest {
		t.Fatalf("конфликт должен отклоняться, получен %d", cresp.StatusCode)
	}

	// импорт sing-box JSON
	imp := `[{"ip_cidr":["149.154.175.100/32"],"action":"route-options","override_address":"2001:b28:f23d:f003::a"}]`
	iresp, err := http.Post(ts.URL+"/api/v1/pools/tg/override/import", "application/json", strings.NewReader(imp))
	if err != nil {
		t.Fatal(err)
	}
	iresp.Body.Close()
	if iresp.StatusCode != http.StatusOK {
		t.Fatalf("импорт: %d", iresp.StatusCode)
	}
	gresp2, err := http.Get(ts.URL + "/api/v1/pools/tg/override")
	if err != nil {
		t.Fatal(err)
	}
	var got2 struct {
		Rules []store.OverrideRule `json:"rules"`
	}
	json.NewDecoder(gresp2.Body).Decode(&got2)
	gresp2.Body.Close()
	if len(got2.Rules) != 1 || got2.Rules[0].Sources[0] != "149.154.175.100/32" {
		t.Fatalf("после импорта: %+v", got2.Rules)
	}
}