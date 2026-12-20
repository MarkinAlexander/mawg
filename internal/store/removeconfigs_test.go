package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mawg/internal/wgconf"
)

const rcKeyA = "QUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUE="
const rcKeyB = "QkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkI="

func rcBody(priv, host string) []byte {
	return []byte("[Interface]\nPrivateKey = " + priv + "\nAddress = 10.2.0.2/32\n\n[Peer]\nPublicKey = " + rcKeyB + "\nEndpoint = " + host + ":51820\nAllowedIPs = 0.0.0.0/0\n")
}

func rcPool(t *testing.T) *Store {
	t.Helper()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreatePool("proton", PoolSettings{Platform: PlatformKeenetic, KeeneticSlot: "Wireguard4"}); err != nil {
		t.Fatal(err)
	}
	var in []wgconf.NamedConfig
	for i, h := range []string{"nl-1.example.net", "nl-2.example.net", "jp-1.example.net"} {
		_ = i
		b := rcBody(rcKeyA, h)
		cfg, err := wgconf.Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		in = append(in, wgconf.NamedConfig{OriginalName: h + ".conf", Raw: b, Config: cfg})
	}
	if _, _, err := st.AddConfigs("proton", in); err != nil {
		t.Fatal(err)
	}
	return st
}

func rcFiles(t *testing.T, st *Store) []string {
	t.Helper()
	ents, err := os.ReadDir(st.PoolDir("proton"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// массовое удаление выбранного: одна запись конфига, файлы убраны,
// остальные на месте; пережившее открытие стора видит тот же состав
func TestRemoveConfigsSelected(t *testing.T) {
	st := rcPool(t)
	n, err := st.RemoveConfigs("proton", []string{"nl-1-example-net.conf", "jp-1-example-net.conf"})
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	p, _ := st.Pool("proton")
	if len(p.Configs) != 1 || p.Configs[0].File != "nl-2-example-net.conf" {
		t.Fatalf("остаток: %+v", p.Configs)
	}
	files := rcFiles(t, st)
	if len(files) != 1 || files[0] != "nl-2-example-net.conf" {
		t.Fatalf("файлы: %v", files)
	}
	re, err := Open(filepath.Dir(filepath.Dir(st.PoolDir("proton"))))
	if err != nil {
		t.Fatal(err)
	}
	if p2, _ := re.Pool("proton"); len(p2.Configs) != 1 {
		t.Fatalf("после переоткрытия: %+v", p2.Configs)
	}
}

// всё сразу: файлов == nil. Пустой пул остаётся пустым
func TestRemoveConfigsAll(t *testing.T) {
	st := rcPool(t)
	n, err := st.RemoveConfigs("proton", nil)
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if p, _ := st.Pool("proton"); len(p.Configs) != 0 {
		t.Fatalf("остаток: %+v", p.Configs)
	}
	if files := rcFiles(t, st); len(files) != 0 {
		t.Fatalf("файлы: %v", files)
	}
}

// несуществующие имена в списке не ошибка; ничего не выбрано - 0 и nil
func TestRemoveConfigsMissingAndNone(t *testing.T) {
	st := rcPool(t)
	if n, err := st.RemoveConfigs("proton", nil); err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if n, err := st.RemoveConfigs("proton", nil); err != nil || n != 0 {
		t.Fatalf("пустой пул: n=%d err=%v", n, err)
	}
	st = rcPool(t)
	if n, err := st.RemoveConfigs("proton", []string{"nope.conf"}); err != nil || n != 0 {
		t.Fatalf("нет совпадений: n=%d err=%v", n, err)
	}
	if p, _ := st.Pool("proton"); len(p.Configs) != 3 {
		t.Fatalf("состав изменился: %+v", p.Configs)
	}
}

// Premium-пул не разбирается по конфигам: только целиком
func TestRemoveConfigsPremiumRejected(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.CreatePool("premium", PoolSettings{Platform: PlatformOpenwrt, OpenwrtProto: "amneziawg"})
	if _, err := st.ImportPremium("premium", "synthetic-subscription", "RU"); err != nil {
		t.Fatalf("import: %v", err)
	}
	if _, err := st.RemoveConfigs("premium", nil); err == nil || !strings.Contains(err.Error(), "Premium") {
		t.Fatalf("ожидал отказ Premium, err=%v", err)
	}
}
