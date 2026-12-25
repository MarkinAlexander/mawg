package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"mawg/internal/ghdl"
	"mawg/internal/singbox"
)

const (
	Repo         = "MarkinAlexander/mawg"
	InstallURL   = "https://raw.githubusercontent.com/" + Repo + "/main/install.sh"
	latestAPIURL = "https://api.github.com/repos/" + Repo + "/releases/latest"
	latestWebURL = "https://github.com/" + Repo + "/releases/latest"
)

type Release struct {
	Tag    string `json:"tag_name"`
	URL    string `json:"html_url"`
	Assets []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

// httpGet/httpGetNoRedirect - подменяются в тестах
var (
	httpGet           = defaultHTTPGet
	httpGetNoRedirect = defaultHTTPGetNoRedirect
)

func defaultHTTPGet(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(req)
}

// defaultHTTPGetNoRedirect - без следования за редиректом: веб-страница
// /releases/latest отвечает 302, тег живёт в Location
func defaultHTTPGetNoRedirect(ctx context.Context, url string) (*http.Response, error) {
	noRedirect := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return noRedirect.Do(req)
}

func Latest(ctx context.Context) (Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := httpGet(ctx, latestAPIURL)
	if err == nil {
		var rel Release
		derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK && derr == nil && rel.Tag != "" {
			return rel, nil
		}
		if resp.StatusCode == http.StatusOK && derr != nil {
			return Release{}, derr
		}
		err = fmt.Errorf("github api ответил %d", resp.StatusCode)
	}
	// api.github.com бьётся rate-limit'ом по IP роутера (живой кейс
	// 11.2026: панель молча считала «обновлений нет», пока вышел релиз);
	// веб-страница релиза лимитов не знает: тег - в Location редиректа
	if rel, werr := latestViaRedirect(ctx); werr == nil {
		return rel, nil
	}
	return Release{}, fmt.Errorf("github недоступен: %v", err)
}

func latestViaRedirect(ctx context.Context) (Release, error) {
	resp, err := httpGetNoRedirect(ctx, latestWebURL)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode/100 != 3 || loc == "" {
		return Release{}, fmt.Errorf("веб-релиз ответил %d", resp.StatusCode)
	}
	tag := strings.TrimSpace(loc)
	if i := strings.LastIndex(loc, "/tag/"); i >= 0 {
		tag = strings.TrimSpace(loc[i+len("/tag/"):])
	}
	if !strings.HasPrefix(tag, "v") {
		return Release{}, fmt.Errorf("редирект без тега: %s", loc)
	}
	return Release{Tag: tag, URL: "https://github.com/" + Repo + "/releases/tag/" + tag}, nil
}

// verBase убирает суффикс дев-сборки (v0.6.11-dev39, git-describe
// 0.6.12-49-gabc): обновление сравнивает базовые тройки. Слово владельца
// 2026-10-18: дев-версии обязаны уметь обновляться на релизы - так он
// проверяет механизм автообновления (дев 6.11 -> релиз 6.12 = обновление;
// дев 6.11 -> релиз 6.11 = нет, дев свежее своего релиза).
func verBase(v string) string {
	if i := strings.IndexByte(v, '-'); i >= 0 {
		return v[:i]
	}
	return v
}

func verParts(s string) []int {
	var out []int
	for _, part := range strings.Split(s, ".") {
		n := 0
		fmt.Sscanf(part, "%d", &n)
		out = append(out, n)
	}
	return out
}

func newer(current, latest string) bool {
	c := verBase(strings.TrimPrefix(strings.TrimSpace(current), "v"))
	l := verBase(strings.TrimPrefix(strings.TrimSpace(latest), "v"))
	if c == "" || c == "dev" || l == "" || c == l {
		return false
	}
	// N частей (косметические 4-частные релизы вида 0.7.3.1): недостающие
	// части = 0, сравнение лексикографическое по числам
	cc, ll := verParts(c), verParts(l)
	for i := 0; i < len(cc) || i < len(ll); i++ {
		a, b := 0, 0
		if i < len(cc) {
			a = cc[i]
		}
		if i < len(ll) {
			b = ll[i]
		}
		if a != b {
			return b > a
		}
	}
	return false
}

type CheckInfo struct {
	Current string `json:"current"`
	Latest  string `json:"latest"`
	Update  bool   `json:"update"`
	URL     string `json:"url,omitempty"`
	Error   string `json:"error,omitempty"`
}

// AssetSuffix - имя ассета релиза под архитектуру в терминах детекта mawg
// (singbox.DetectLxArch): mipsle-softfloat -> mipsle и т.д. Релизы собирает
// CI матрицей mipsle/mips/arm64/arm/386/amd64/riscv64 (build.yml), файлы
// называют mawg-linux-<suffix>.
func AssetSuffix(mawgArch string) string {
	switch mawgArch {
	case "mipsle-softfloat":
		return "mipsle"
	case "mips-softfloat":
		return "mips"
	case "arm64":
		return "arm64"
	case "armv7":
		return "arm" // CI собирает goarm=5: работает на всей линейки armv5+
	case "386":
		return "386"
	case "amd64":
		return "amd64"
	case "riscv64":
		return "riscv64"
	}
	return ""
}

// VersionRelation - отношение загруженной версии к текущей для ручной
// установки: same | newer | older (база без дев-суффиксов, как newer).
func VersionRelation(current, other string) string {
	c := verBase(strings.TrimPrefix(strings.TrimSpace(current), "v"))
	o := verBase(strings.TrimPrefix(strings.TrimSpace(other), "v"))
	if c == o {
		return "same"
	}
	if newer(c, o) {
		return "newer"
	}
	return "older"
}

func Check(ctx context.Context, current string) CheckInfo {
	rel, err := Latest(ctx)
	if err != nil {
		return CheckInfo{Current: current, Error: err.Error()}
	}
	return CheckInfo{
		Current: current,
		Latest:  rel.Tag,
		Update:  newer(current, rel.Tag),
		URL:     rel.URL,
	}
}

// Run ставит обновление через install.sh релиза. Бинарь качаем сами: с
// прогрессом для панели и проверкой sha256, установщику отдаём готовый
// файл (MAWG_BINARY) - свой download он в этом случае пропускает.
// Предзагрузка best effort: не вышел тег, архитектура или сумма - не
// беда, install.sh скачает сам, как раньше, только без прогресса.
func Run(ctx context.Context, onProgress func(done, total int64)) error {
	// -u = режим обновления: без opkg/apk update и проверки пакетов, только
	// скачивание бинаря существующим curl/wget. Инсталляционный путь гонял
	// pkg update на каждый mawg update - на медленных зеркалах это минуты.
	// Таймаут всё равно щедрый: качать бинарь с github тоже небыстро.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	resp, err := httpGet(ctx, InstallURL)
	if err != nil {
		return fmt.Errorf("не скачать install.sh: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("install.sh ответил %d", resp.StatusCode)
	}
	tmp := "/tmp/mawg-install.sh"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, io.LimitReader(resp.Body, 1<<20)); err != nil {
		f.Close()
		return err
	}
	f.Close()
	cmd := exec.CommandContext(ctx, "sh", tmp, "-u")
	if pre := preDownload(ctx, onProgress); pre != "" {
		defer os.Remove(pre)
		cmd.Env = append(os.Environ(), "MAWG_BINARY="+pre)
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// preDownload - бинарь нового релиза в tmp с прогрессом и проверкой
// sha256; пустая строка - не вышло, установщик скачает сам
func preDownload(ctx context.Context, onProgress func(done, total int64)) string {
	rel, err := Latest(ctx)
	if err != nil {
		return ""
	}
	asset, err := AssetForSelf()
	if err != nil {
		return ""
	}
	base := "https://github.com/" + Repo + "/releases/download/" + rel.Tag
	f, err := os.CreateTemp("", "mawg-update-*")
	if err != nil {
		return ""
	}
	p := f.Name()
	f.Close()
	if _, err := ghdl.FetchTo(ctx, base+"/"+asset, p, onProgress); err != nil {
		os.Remove(p)
		return ""
	}
	if !sumMatches(ctx, base+"/sha256sum.txt", asset, p) {
		os.Remove(p)
		return ""
	}
	return p
}

// sumMatches - sha256 файла против строки ассета в sha256sum.txt релиза.
// Недоступный файл сумм не блокирует обновление (install.sh в том же
// случае предупреждает и продолжает), расхождение - блокирует.
func sumMatches(ctx context.Context, sumURL, asset, path string) bool {
	tmp := path + ".sha256"
	if _, err := ghdl.FetchTo(ctx, sumURL, tmp, nil); err != nil {
		os.Remove(tmp)
		return true
	}
	defer os.Remove(tmp)
	data, err := os.ReadFile(tmp)
	if err != nil {
		return true
	}
	want := ""
	for _, ln := range strings.Split(string(data), "\n") {
		fields := strings.Fields(ln)
		if len(fields) == 2 && fields[1] == asset {
			want = fields[0]
		}
	}
	if want == "" {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == want
}

// AssetForSelf - имя релизного ассета под архитектуру этого роутера
// (mawg-linux-<suffix>); детект тот же, что у панели и CI.
func AssetForSelf() (string, error) {
	a, _, err := singbox.DetectLxArch()
	if err != nil {
		return "", err
	}
	s := AssetSuffix(a)
	if s == "" {
		return "", fmt.Errorf("неизвестная архитектура %s", a)
	}
	return "mawg-linux-" + s, nil
}
