package sniq

// Релизы sniq на GitHub: per-arch tar-архивы sniq-<tag>-linux-<arch>.tar.gz
// (внутри каталог с бинарём, конфигом и обоими init-скриптами). Архитектуру
// берём тем же детектом, что и ядра движков (opkg -> ELF -> uname), маппим
// в имена архивов релиза.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"mawg/internal/singbox"
)

const Repo = "MarkinAlexander/sniq"

type ReleaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

type Release struct {
	Tag    string         `json:"tag_name"`
	Assets []ReleaseAsset `json:"assets"`
}

// AssetArch - имя архива sniq для архитектуры в терминах mawg
// (singbox.DetectLxArch: mipsle-softfloat, arm64, ...). mipsel у sniq
// собран soft-float musl - как раз Кинетик.
func AssetArch(mawgArch string) string {
	switch mawgArch {
	case "mipsle-softfloat":
		return "linux-mipsel"
	case "mips-softfloat":
		return "linux-mips"
	case "arm64":
		return "linux-arm64"
	case "armv7":
		return "linux-arm"
	case "386":
		return "linux-x86"
	case "amd64":
		return "linux-x86_64"
	case "riscv64":
		return "linux-riscv64"
	}
	return ""
}

func (r Release) Asset(mawgArch string) (ReleaseAsset, bool) {
	arch := AssetArch(mawgArch)
	if arch == "" {
		return ReleaseAsset{}, false
	}
	// имя = sniq-<версия>-<арх>.tar.gz; тег с "v" ассет может не повторять
	// (живой релиз v0.1.0 собран файлами sniq-0.1.0-…) - принимаем оба
	want := fmt.Sprintf("sniq-%s-%s.tar.gz", strings.TrimPrefix(r.Tag, "v"), arch)
	wantV := fmt.Sprintf("sniq-%s-%s.tar.gz", r.Tag, arch)
	for _, a := range r.Assets {
		if a.Name == want || a.Name == wantV {
			return a, true
		}
	}
	return ReleaseAsset{}, false
}

// DetectArch - архитектура роутера в терминах ассетов sniq.
func DetectArch() (string, string, error) {
	return singbox.DetectLxArch()
}

// LatestReleaseFn подменяется в тестах.
var LatestReleaseFn = func(ctx context.Context) (Release, error) {
	url := "https://api.github.com/repos/" + Repo + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Release{}, fmt.Errorf("GitHub API: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return Release{}, err
	}
	if out.Tag == "" {
		return Release{}, fmt.Errorf("GitHub API отдал релиз без тега")
	}
	return out, nil
}
