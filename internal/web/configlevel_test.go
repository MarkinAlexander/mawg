package web

import (
	"strings"
	"testing"

	"mawg/internal/store"
	"mawg/internal/wgconf"
)

// Антиобфускация и уровни в карточке пула: голому конфигу - AWG-вариант,
// 2.0 и 3.x - снутый вариант (комментарии остаются) и как есть.

const protonLikeWebConf = `[Interface]
PrivateKey = RRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRRR=
Address = 10.2.0.2/32
MTU = 1280
Jc = 3
Jmin = 1
Jmax = 3
I1 = <b 0xc2ababababababababababababababababababababababababababababababababababababababababababababababababababababababababababab>

[Peer]
# Server: US-FREE#34
PublicKey = DDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDD=
Endpoint = 203.0.113.44:51820
AllowedIPs = 0.0.0.0/0, ::/0
`

func TestPoolConfigLevelDownloads(t *testing.T) {
	ts, _, st := warpTestServer(t)
	if _, err := st.CreatePool("proton2", store.PoolSettings{Platform: "fake"}); err != nil {
		t.Fatal(err)
	}
	cfg2, err := wgconf.Parse([]byte(protonLikeWebConf))
	if err != nil {
		t.Fatalf("фикстура 2.0: %v", err)
	}
	if _, _, err := st.AddConfigs("proton2", []wgconf.NamedConfig{{OriginalName: "us34", Raw: []byte(protonLikeWebConf), Config: cfg2}}); err != nil {
		t.Fatal(err)
	}
	// 3.x - рядом (HP-ключ делает уровень awg3)
	raw3 := strings.Replace(strings.Replace(strings.Replace(protonLikeWebConf, "SSSSSSSSSSzLHCHCqpUPL9mypYmlDoEpbkl9+60DCBs9TTT=", strings.Repeat("D", 43)+"=", 1), "51820", "51821", 1), "MTU = 1280", "MTU = 1280\nHeaderProtectionKey = AAAA", 1)
	cfg3, err := wgconf.Parse([]byte(raw3))
	if err != nil {
		t.Fatalf("фикстура 3.x: %v", err)
	}
	if _, _, err := st.AddConfigs("proton2", []wgconf.NamedConfig{{OriginalName: "awg3", Raw: []byte(raw3), Config: cfg3}}); err != nil {
		t.Fatal(err)
	}

	// /status несёт уровень - панель по нему рисует кнопки, и версию -
	// по ней рисует чип у имени
	statusBody := warpGetBody(mustGet(t, ts.URL+"/api/v1/status"))
	if !strings.Contains(statusBody, `"awg":"awg2"`) || !strings.Contains(statusBody, `"awg":"awg3"`) {
		t.Error("в /status нет уровней конфигов")
	}
	if !strings.Contains(statusBody, `"awgVer":"awg2.0"`) || !strings.Contains(statusBody, `"awgVer":"awg3.0"`) {
		t.Error("в /status нет версий конфигов")
	}

	// 2.0: variant=plain - антиобфускация, комментарии остаются
	plain := warpGetBody(mustGet(t, ts.URL+"/api/v1/pools/proton2/configs/us34.conf?variant=plain"))
	if strings.Contains(plain, "Jc = 3") || strings.Contains(plain, "I1 = <b") {
		t.Error("поля обфускации не снялись")
	}
	if !strings.Contains(plain, "# Server: US-FREE#34") || !strings.Contains(plain, "Endpoint = 203.0.113.44:51820") {
		t.Error("снутый конфиг потерял комментарии/пиры")
	}
	if _, err := wgconf.Parse([]byte(plain)); err != nil {
		t.Errorf("снутый конфиг не разбирается: %v", err)
	}

	// 2.0: variant=awg - конфиг уже обфусцирован, отдаётся как есть
	awgBack := warpGetBody(mustGet(t, ts.URL+"/api/v1/pools/proton2/configs/us34.conf?variant=awg"))
	if !strings.Contains(awgBack, "Jc = 3") || strings.Contains(awgBack, "Jc = 4") {
		t.Error("AWG-вариант поверх 2.0 должен отдавать конфиг без изменений")
	}

	// 3.x: variant=plain снимает и 3.x-поля (HP-ключ), комментарии остаются;
	// заведётся ли голый - забота скачивающего
	plain3 := warpGetBody(mustGet(t, ts.URL+"/api/v1/pools/proton2/configs/awg3.conf?variant=plain"))
	if strings.Contains(plain3, "HeaderProtectionKey") || strings.Contains(plain3, "Jc = 3") {
		t.Error("3.x-поля не снялись")
	}
	if !strings.Contains(plain3, "# Server: US-FREE#34") || !strings.Contains(plain3, "Endpoint = 203.0.113.44:51821") {
		t.Error("снутый 3.x потерял комментарии/пиры")
	}
	if _, err := wgconf.Parse([]byte(plain3)); err != nil {
		t.Errorf("снутый 3.x не разбирается: %v", err)
	}
	// 3.x: raw без вариантов - отдаётся как есть
	rawBody := warpGetBody(mustGet(t, ts.URL+"/api/v1/pools/proton2/configs/awg3.conf"))
	if !strings.Contains(rawBody, "HeaderProtectionKey") {
		t.Error("raw 3.x конфиг изменился")
	}
}
