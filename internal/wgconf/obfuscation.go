package wgconf

import (
	"strconv"
	"strings"
)

// Уровни обфускации конфига и антиобфускация: снять поля чтобы получить
// голый, комментарии оставить, всё что от АВГ - удалить. Кнопки
// скачивания в панели - по уровню: голый -> WG как есть, AWG-вариант с
// добавленными полями; AWG 2.0 -> WG (антиобфускация) и AWG как есть;
// AWG 3.x -> те же два: WG снимает весь набор (голым настоящий 3.x
// скорее всего не заведётся - риск того, кто скачал), AWG как есть.

const (
	AwgPlain = "plain" // чистый WireGuard
	Awg2     = "awg2"  // обфускация 2.0: Jc/Jmin/Jmax, S1-S4, H1-H4, I1-I5
	Awg3     = "awg3"  // 3.x: HP-ключ, таймеры, L/J-параметры - в WG не переводим
)

// версии для чипа у имени конфига: минимальная AmneziaWG, которая его
// поднимет. 3.0 - HP-ключ, контент-паддинг, таймеры handshake; 3.1 -
// только флаги random_trailers/disable_cookies. <r>-маркеры в I-полях
// версии не двигают: они живут с v1.5, и kmod получает их как готовые
// блобы через awg-tools
const (
	AwgVerWG = "wg"
	AwgVer20 = "awg2.0"
	AwgVer30 = "awg3.0"
	AwgVer31 = "awg3.1"
)

// AwgVersionOf - версия чипа для текста конфига ("", если не разобрать).
func AwgVersionOf(data []byte) string {
	cfg, err := Parse(data)
	if err != nil {
		return ""
	}
	return cfg.AwgVer()
}

// AwgVer - минимальная версия AmneziaWG для разобранного конфига.
func (c Config) AwgVer() string {
	p := c.AWG
	if awgFlagOn(p.RandomTrailers) || awgFlagOn(p.DisableCookies) {
		return AwgVer31
	}
	if p.AWG3() {
		return AwgVer30
	}
	if p.Present() {
		return AwgVer20
	}
	return AwgVerWG
}

// AwgLevelOf - уровень обфускации текста конфига ("", если не разобрать).
func AwgLevelOf(data []byte) string {
	cfg, err := Parse(data)
	if err != nil {
		return ""
	}
	return cfg.AwgLevel()
}

// AwgLevel - уровень обфускации разобранного конфига.
func (c Config) AwgLevel() string {
	if c.AWG.AWG3() {
		return Awg3
	}
	if c.AWG.Present() {
		return Awg2
	}
	return AwgPlain
}

// awgStripKeys - имена полей, составляющие обфускацию AmneziaWG: весь
// набор 2.0 плюс 3.x (HP-ключ, паддинг, таймеры, J1-J3, L1-L25).
var awgStripKeys = map[string]bool{
	"Jc": true, "Jmin": true, "Jmax": true,
	"S1": true, "S2": true, "S3": true, "S4": true,
	"H1": true, "H2": true, "H3": true, "H4": true,
	"I1": true, "I2": true, "I3": true, "I4": true, "I5": true,
	"J1": true, "J2": true, "J3": true,
	"HeaderProtectionKey":      true,
	"ContentPaddingAddition":   true,
	"RekeyAfterTime":           true,
	"RekeyTimeout":             true,
	"RejectAfterTime":          true,
	"KeepaliveTimeout":         true,
	"MaxHandshakeAttempts":     true,
	"RandomTrailers":           true,
	"DisableCookies":           true,
}

func isAwgStripKey(key string) bool {
	if awgStripKeys[key] {
		return true
	}
	// L1-L25 (контент-паддинг 3.x)
	if len(key) >= 2 && key[0] == 'L' {
		if n, err := strconv.Atoi(key[1:]); err == nil && n >= 1 && n <= 25 {
			return true
		}
	}
	return false
}

// StripAWGParams - снять поля обфускации, оставив чистый WireGuard:
// комментарии (#/;) и все прочие строки сохраняются как есть.
func StripAWGParams(data []byte) []byte {
	lines := strings.Split(string(data), "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		trim := strings.TrimSpace(ln)
		if trim == "" || strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, ";") {
			out = append(out, ln)
			continue
		}
		key := trim
		if i := strings.IndexByte(trim, '='); i >= 0 {
			key = strings.TrimSpace(trim[:i])
		}
		if isAwgStripKey(key) {
			continue
		}
		out = append(out, ln)
	}
	return []byte(strings.Join(out, "\n"))
}
