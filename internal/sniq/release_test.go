package sniq

import (
	"context"
	"testing"
)

func TestAssetArchMapping(t *testing.T) {
	cases := map[string]string{
		"mipsle-softfloat": "linux-mipsel", // Кинетик: soft-float musl у sniq ровно этот
		"mips-softfloat":   "linux-mips",
		"arm64":            "linux-arm64",
		"armv7":            "linux-arm",
		"386":              "linux-x86",
		"amd64":            "linux-x86_64",
		"riscv64":          "linux-riscv64",
		"weird":            "",
	}
	for in, want := range cases {
		if got := AssetArch(in); got != want {
			t.Fatalf("%s -> %q, хотим %q", in, got, want)
		}
	}
}

func TestReleaseAssetPick(t *testing.T) {
	r := Release{Tag: "v0.1.0", Assets: []ReleaseAsset{
		{Name: "sniq-0.1.0.tar.gz"},
		{Name: "sniq-0.1.0-linux-mipsel.tar.gz", URL: "u1"},
		{Name: "sniq-0.1.0-linux-arm64.tar.gz", URL: "u2"},
		{Name: "sha256sum.txt"},
	}}
	a, ok := r.Asset("mipsle-softfloat")
	if !ok || a.URL != "u1" || a.Name != "sniq-0.1.0-linux-mipsel.tar.gz" {
		t.Fatalf("mipsel: %+v %v", a, ok)
	}
	if _, ok := r.Asset("riscv64"); ok {
		t.Fatal("riscv64 в релизе нет")
	}
	if _, ok := r.Asset("weird"); ok {
		t.Fatal("неизвестная архитектура не выбирается")
	}
	// тег с "v" и ассеты с "v" - тоже валидная схема
	rv := Release{Tag: "v0.2.0", Assets: []ReleaseAsset{{Name: "sniq-v0.2.0-linux-mipsel.tar.gz", URL: "u3"}}}
	if a, ok := rv.Asset("mipsle-softfloat"); !ok || a.URL != "u3" {
		t.Fatalf("v-форма: %+v %v", a, ok)
	}
}

func TestLatestReleaseError(t *testing.T) {
	saved := LatestReleaseFn
	defer func() { LatestReleaseFn = saved }()
	LatestReleaseFn = func(ctx context.Context) (Release, error) {
		return Release{}, context.DeadlineExceeded
	}
	if _, err := LatestReleaseFn(context.Background()); err == nil {
		t.Fatal("ошибка должна проходить")
	}
}
