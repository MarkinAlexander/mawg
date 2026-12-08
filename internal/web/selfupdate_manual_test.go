package web

// Ручная установка бинаря mawg (загрузка из релиза, повышение и откат):
// фаза проверки (архитектура/версия) и фаза применения (подмена бинаря,
// бэкап, рестарт). Сети и реального exec здесь нет - секи.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mawg/internal/magitrickle"
	"mawg/internal/platform/fake"
	"mawg/internal/rotator"
	"mawg/internal/selfupdate"
	"mawg/internal/store"
)

func newSelfupdateServer(t *testing.T) (*httptest.Server, *Server) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fb := fake.New()
	e := rotator.New(st, fb, magitrickle.New("http://127.0.0.1:1"))
	srv := New(st, e, fb, nil, "v9.9.9", nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, srv
}

// секи ручной установки: архитектура mipsle, версия из «запуска», свой
// бинарь и рестарт-заглушка
func manualSeams(t *testing.T, binPath string, version string) *[]string {
	t.Helper()
	restarts := &[]string{}
	oldAsset, oldRun, oldSelf, oldRestart := mawgAssetOverride, mawgVersionRun, mawgSelfPath, mawgRestartFn
	mawgAssetOverride = "mipsle"
	mawgVersionRun = func(path string) (string, error) { return version + "\n", nil }
	mawgSelfPath = func() (string, error) { return binPath, nil }
	mawgRestartFn = func(s *Server) error {
		*restarts = append(*restarts, "restart")
		return nil
	}
	t.Cleanup(func() {
		mawgAssetOverride, mawgVersionRun, mawgSelfPath, mawgRestartFn = oldAsset, oldRun, oldSelf, oldRestart
	})
	return restarts
}

func postJSONTo(t *testing.T, url string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestManualInfoNamesAsset(t *testing.T) {
	ts, _ := newSelfupdateServer(t)
	old := mawgAssetOverride
	mawgAssetOverride = "mipsle"
	t.Cleanup(func() { mawgAssetOverride = old })
	resp, err := http.Get(ts.URL + "/api/v1/system/update/manual-info")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	if out["assetName"] != "mawg-linux-mipsle" || out["current"] != "v9.9.9" {
		t.Fatalf("manual-info: %v", out)
	}
	if !strings.Contains(out["releasesURL"].(string), "github.com") {
		t.Fatalf("releasesURL: %v", out["releasesURL"])
	}
}

func TestManualUploadAnalyzeAndApply(t *testing.T) {
	ts, _ := newSelfupdateServer(t)
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "mawg")
	os.WriteFile(bin, []byte("OLD-BINARY"), 0o755)
	restarts := manualSeams(t, bin, "v0.8.14")

	// фаза 1: mipsle-ELF проходит проверку, версия и отношение видны
	code, out := uploadMultipartRaw(t, ts.URL+"/api/v1/system/update/upload", "mawg-linux-mipsle", elfContent("mipsle-softfloat", 3<<20))
	if code != http.StatusOK || out["ok"] != true || out["version"] != "v0.8.14" || out["relation"] != "older" {
		t.Fatalf("analyze: code=%d out=%v", code, out)
	}

	// фаза 2: бинарь подменён, старый сохранён, рестарт звался
	code, out = postJSONTo(t, ts.URL+"/api/v1/system/update/upload/apply")
	if code != http.StatusOK || out["ok"] != "restarting" || out["to"] != "v0.8.14" || out["from"] != "v9.9.9" {
		t.Fatalf("apply: code=%d out=%v", code, out)
	}
	got, _ := os.ReadFile(bin)
	if string(got) != string(elfContent("mipsle-softfloat", 3<<20))[:len(got)] || len(got) != 3<<20 {
		t.Fatalf("бинарь не подменён: %d байт", len(got))
	}
	bak, _ := os.ReadFile(bin + ".pre-manual")
	if string(bak) != "OLD-BINARY" {
		t.Fatalf("бэкап: %q", bak)
	}
	if len(*restarts) != 1 {
		t.Fatalf("рестарты: %v", *restarts)
	}
	// повторный apply без новой загрузки - отказ
	if _, out = postJSONTo(t, ts.URL+"/api/v1/system/update/upload/apply"); out["error"] == nil {
		t.Fatalf("повторный apply должен отказывать: %v", out)
	}
}

func TestManualUploadRejectsWrongArchAndGarbage(t *testing.T) {
	ts, _ := newSelfupdateServer(t)
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "mawg")
	os.WriteFile(bin, []byte("OLD"), 0o755)
	manualSeams(t, bin, "v0.8.14")

	// чужая архитектура
	_, out := uploadMultipartRaw(t, ts.URL+"/api/v1/system/update/upload", "mawg-linux-arm64", elfContent("amd64", 3<<20))
	if errText(out) == "" || !strings.Contains(errText(out), "роутер - mipsle") {
		t.Fatalf("чужая архитектура: %v", out)
	}
	// мусор
	_, out = uploadMultipartRaw(t, ts.URL+"/api/v1/system/update/upload", "x", []byte("не бинарь"))
	if errText(out) == "" {
		t.Fatalf("мусор прошёл: %v", out)
	}
	// мелкий файл
	_, out = uploadMultipartRaw(t, ts.URL+"/api/v1/system/update/upload", "x", elfContent("mipsle-softfloat", 100_000))
	if errText(out) == "" || !strings.Contains(errText(out), "мал") {
		t.Fatalf("мелкий: %v", out)
	}
	// после отказов apply нечего применять
	_, out = postJSONTo(t, ts.URL+"/api/v1/system/update/upload/apply")
	if out["error"] == nil {
		t.Fatalf("apply после отказов: %v", out)
	}
}

func TestVersionRelationAndAssetSuffix(t *testing.T) {
	cases := []struct{ current, other, want string }{
		{"v0.8.15", "v0.8.14", "older"},
		{"v0.8.14", "v0.8.15", "newer"},
		{"v0.8.15-dev3", "v0.8.15", "same"},
		{"v0.8.15", "v0.8.15.1", "newer"},
	}
	for _, c := range cases {
		if got := selfupdate.VersionRelation(c.current, c.other); got != c.want {
			t.Fatalf("%s vs %s: %s, хотим %s", c.current, c.other, got, c.want)
		}
	}
	suffixes := map[string]string{
		"mipsle-softfloat": "mipsle", "mips-softfloat": "mips",
		"arm64": "arm64", "armv7": "arm", "386": "386",
		"amd64": "amd64", "riscv64": "riscv64", "weird": "",
	}
	for in, want := range suffixes {
		if got := selfupdate.AssetSuffix(in); got != want {
			t.Fatalf("%s -> %q, хотим %q", in, got, want)
		}
	}
}
