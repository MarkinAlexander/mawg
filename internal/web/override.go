package web

// IP Override (Native Relay): исполнительная часть - MagiTrickle (rev27+),
// MAWG только control plane (§15 ТЗ переноса). Конфигурация хранится в
// модели группы MT (Group.IpOverride) - единственный источник истины;
// собственного хранилища у функции в MAWG нет. Endpoints работают с
// группами MT:
//
//	GET  /api/v1/mt/groups/{id}/override        - прочитать конфигурацию
//	PUT  /api/v1/mt/groups/{id}/override        - заменить конфигурацию
//	POST /api/v1/mt/groups/{id}/override/import - импорт JSON sing-box
//	GET  /api/v1/relay/status                   - состояние relay (прокси MT)
//
// На ревизиях MT без поддержки (rev26-) endpoints отвечают 409 с
// пояснением: функция не показывается в UI и поле ipOverride в PUT группы
// не отправляется - старый API его молча проигнорирует, а держать
// собственную исполнительную копию конфигурации запрещено (§15, §23).

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"

	"mawg/internal/magitrickle"
)

// errOverrideUnsupported - единый ответ на ревизиях MT без IP Override
// (rev27+ понимает поле ipOverride группы, REDIRECT-перехват и
// GET /api/v1/relay/status).
var errOverrideUnsupported = fmt.Errorf("IP Override требует MagiTrickle rev27+: обновите форк (панель → MagiTrickle → обновление)")

// groupOverrideGet - GET /api/v1/groups/{id}/override
// source=runtime - состояние из рантайма MT, минуя черновик: окно
// привязки сверяет показываемое (черновик) с исполняемым, чтобы
// подсветить неприменённый черновик (прод-кейс 18.12: тумблер выключен
// в черновике, Применить серый, а MT исполняет старую привязку).
func (s *Server) groupOverrideGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.mtOverrideCapable(r.Context()) {
		writeErr(w, errOverrideUnsupported)
		return
	}
	var groups []magitrickle.Group
	if r.URL.Query().Get("source") == "runtime" {
		var err error
		groups, _, err = s.mtSnapshotCached()
		if err != nil {
			writeErr(w, err)
			return
		}
	} else if draft, active := s.draftRead(); active {
		groups = draft
	} else {
		var err error
		groups, _, err = s.mtSnapshotCached()
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	g, ok := groupByID(groups, id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	out := map[string]any{"enabled": false, "rules": []magitrickle.OverrideRule{}}
	if g.IpOverride != nil {
		out["enabled"] = g.IpOverride.Enabled
		if g.IpOverride.Rules != nil {
			out["rules"] = g.IpOverride.Rules
		}
	}
	if s.engine != nil {
		out["ipv6Status"] = s.engine.IPv6GroupStatus(g)
	} else {
		out["ipv6Status"] = "unknown"
	}
	writeJSON(w, http.StatusOK, out)
}

// groupOverridePut - PUT /api/v1/groups/{id}/override
// Тело: {"enabled": bool, "rules": [...]}. Полная замена подобъекта
// ipOverride группы; остальные поля группы не трогаются (точечная мутация,
// отсутствие поля ipOverride у других групп MT трактует как «конфигурацию
// не менять», §14.1). Валидация адресов - быстрая локальная проверка до
// отправки; авторитетная валидация и применение - на стороне MT (§13:
// частично применённая конфигурация не публикуется, ошибка возвращается
// целиком).
func (s *Server) groupOverridePut(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.mtOverrideCapable(r.Context()) {
		writeErr(w, errOverrideUnsupported)
		return
	}
	var req struct {
		Enabled          bool                       `json:"enabled"`
		Rules            []magitrickle.OverrideRule `json:"rules"`
		AddGroupSubnets  []string                   `json:"addGroupSubnets,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, fmt.Errorf("некорректный JSON: %w", err))
		return
	}
	if err := validateOverrideRules(req.Rules); err != nil {
		writeErr(w, err)
		return
	}
	if !req.Enabled && len(req.AddGroupSubnets) > 0 {
		writeErr(w, fmt.Errorf("подсети классификации можно добавить только вместе с включённым IP Override"))
		return
	}
	var addRules []magitrickle.Rule
	if len(req.AddGroupSubnets) > 0 {
		var bad int
		var reasons []string
		addRules, bad, reasons = magitrickle.ParseImport(strings.Join(req.AddGroupSubnets, "\n"), "subnet", false, false)
		if bad > 0 || len(addRules) == 0 {
			writeErr(w, fmt.Errorf("некорректные подсети группы: %s", strings.Join(reasons, "; ")))
			return
		}
		for i := range addRules {
			ip, network, err := net.ParseCIDR(addRules[i].Rule)
			if err != nil || ip.To4() == nil || network.IP.To4() == nil {
				writeErr(w, fmt.Errorf("некорректная IPv4-подсеть группы %q", addRules[i].Rule))
				return
			}
			addRules[i].Enable = true
		}
	}
	found, added, err := s.setGroupOverride(r, id, &magitrickle.GroupOverride{Enabled: req.Enabled, Rules: req.Rules}, addRules)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true, "group": id, "addedGroupSubnets": added})
}

// groupOverrideImport - POST /api/v1/groups/{id}/override/import
// Тело: JSON sing-box route-options:
// [{"ip_cidr": ["149.154.175.100/32"], "action": "route-options",
//
//	"override_address": "2001:b28:f23d:f003::a"}]
//
// Неподдерживаемые параметры не игнорируются молча - отклоняются (§14.2).
// Порядок правил сохраняется; импорт включает функцию. Ответ - ровно один
// (в старой пуловой реализации было writeJSON + syncRelay со второй
// записью - исправлено, §14.2).
func (s *Server) groupOverrideImport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.mtOverrideCapable(r.Context()) {
		writeErr(w, errOverrideUnsupported)
		return
	}
	var raw []map[string]json.RawMessage
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&raw); err != nil {
		writeErr(w, fmt.Errorf("ожидался JSON-массив правил sing-box: %w", err))
		return
	}
	rules, err := parseSingboxRules(raw)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := validateOverrideRules(rules); err != nil {
		writeErr(w, err)
		return
	}
	if r.URL.Query().Get("preview") == "true" {
		var groups []magitrickle.Group
		if draft, active := s.draftRead(); active {
			groups = draft
		} else {
			var err error
			groups, _, err = s.mtSnapshotCached()
			if err != nil {
				writeErr(w, err)
				return
			}
		}
		if _, ok := groupByID(groups, id); !ok {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"imported": len(rules), "rules": rules})
		return
	}
	found, _, err := s.setGroupOverride(r, id, &magitrickle.GroupOverride{Enabled: true, Rules: rules}, nil)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true, "imported": len(rules), "group": id})
}

// setGroupOverride - точечная мутация IpOverride группы через
// самолечащийся путь записей MT (RetryMTWrite + MutateGroups): имя/цвет/
// источники/правила/порядок группы не затрагиваются (§14.1). Глобальной
// проверки конфликтов CIDR между группами больше нет (§9.2): у групп MT
// есть приоритеты и ограничения по источникам, один адрес может
// обрабатываться по-разному для разных клиентов.
//
// Пишет ВСЕГДА напрямую в MT, минуя черновик: привязка - операционная
// функция (listener relay, перехват), и Применить в окне обязан
// применять (слово владельца 18.12.2026: двухступенчатое «черновик +
// Сохранить» ломало сценарий «включил - применил - добавил правила -
// закрыл»: карточка показывала привязку из черновика, MT её не имел).
// Черновик сразу после записи лечится версией рантайма - иначе
// panel-Сохранить откатил бы привязку и добавленные подсети старой
// копией из черновика.
func (s *Server) setGroupOverride(r *http.Request, id string, ov *magitrickle.GroupOverride, addRules []magitrickle.Rule) (bool, int, error) {
	found := false
	added := 0
	err := s.mtApplyGroups(r.Context(), func(groups []magitrickle.Group) bool {
		for i := range groups {
			if groups[i].ID != id {
				continue
			}
			found = true
			g := &groups[i]
			g.IpOverride = ov
			seen := make(map[string]bool, len(g.Rules)+len(addRules))
			for _, rule := range g.Rules {
				seen[rule.Type+" "+rule.Rule] = true
			}
			for _, rule := range addRules {
				key := rule.Type + " " + rule.Rule
				if seen[key] {
					continue
				}
				seen[key] = true
				g.Rules = append(g.Rules, rule)
				added++
			}
			return true
		}
		return false
	})
	if err != nil {
		return found, added, err
	}
	if found {
		s.syncDraftGroup(r.Context(), id)
	}
	return found, added, nil
}

// syncDraftGroup - при активном черновике копия группы в черновике
// заменяется версией рантайма: окно привязки пишет в MT мимо черновика
// (см. setGroupOverride), устаревшая копия откатила бы привязку при
// следующем panel-Сохранить. Группа, исчезнувшая в рантайме, черновик
// не трогает.
func (s *Server) syncDraftGroup(ctx context.Context, id string) {
	if _, active := s.draftRead(); !active {
		return
	}
	rt, _, err := s.mtSnapshotCached()
	if err != nil {
		return
	}
	var fresh *magitrickle.Group
	for i := range rt {
		if rt[i].ID == id {
			fresh = &rt[i]
			break
		}
	}
	if fresh == nil {
		return
	}
	_ = s.draftMutate(ctx, func(groups []magitrickle.Group) []magitrickle.Group {
		for i := range groups {
			if groups[i].ID == id {
				groups[i] = *fresh
				break
			}
		}
		return groups
	})
}

// relayStatus - GET /api/v1/relay/status: прокси состояния Native Relay
// MagiTrickle (listener'ы, счётчики и активные соединения по группам; §22).
func (s *Server) relayStatus(w http.ResponseWriter, r *http.Request) {
	if !s.mtOverrideCapable(r.Context()) {
		writeErr(w, errOverrideUnsupported)
		return
	}
	st, err := s.mtClient().RelayStatus(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// validateOverrideRules - быстрая локальная проверка таблицы подмены до
// отправки в MT (источники - IPv4 или IPv4-CIDR, цели - IPv4 или IPv6).
// Авторитетная валидация - на стороне MT (relay.ParseSource/ParseTarget);
// здесь только чтобы не тратить медленный bulk-PUT на заведомо битую
// таблицу и отдать UI ошибку до мутации.
func validateOverrideRules(rules []magitrickle.OverrideRule) error {
	for i, rule := range rules {
		if len(rule.Sources) == 0 {
			return fmt.Errorf("правило %d: нужен хотя бы один исходный адрес", i+1)
		}
		for _, src := range rule.Sources {
			src = strings.TrimSpace(src)
			if _, network, err := net.ParseCIDR(src); err == nil {
				if network.IP.To4() == nil {
					return fmt.Errorf("правило %d: источник %q - IPv6-CIDR не поддерживается (нужен IPv4 или IPv4-CIDR)", i+1, src)
				}
				continue
			}
			if ip := net.ParseIP(src); ip == nil || ip.To4() == nil {
				return fmt.Errorf("правило %d: некорректный источник %q (нужен IPv4 или IPv4-CIDR)", i+1, src)
			}
		}
		target := strings.TrimSpace(rule.Target)
		if target == "" {
			return fmt.Errorf("правило %d: нужен адрес назначения", i+1)
		}
		if net.ParseIP(target) == nil {
			return fmt.Errorf("правило %d: некорректная цель %q (нужен IPv4 или IPv6)", i+1, target)
		}
	}
	return nil
}

// parseSingboxRules - разбор правил sing-box в модель MT.
// Допустимые ключи: ip_cidr, action, override_address; действие -
// только route-options с IPv4/IPv6-целью.
func parseSingboxRules(raw []map[string]json.RawMessage) ([]magitrickle.OverrideRule, error) {
	var out []magitrickle.OverrideRule
	for i, obj := range raw {
		for key := range obj {
			switch key {
			case "ip_cidr", "action", "override_address":
			default:
				return nil, fmt.Errorf("правило %d: неподдерживаемый параметр %q (импорт sing-box route-options)", i+1, key)
			}
		}
		var action string
		if raw, ok := obj["action"]; ok {
			if err := json.Unmarshal(raw, &action); err != nil || strings.TrimSpace(string(raw)) == "null" {
				return nil, fmt.Errorf("правило %d: action должен быть строкой route-options", i+1)
			}
			if action != "" && action != "route-options" {
				return nil, fmt.Errorf("правило %d: действие %q не поддерживается (нужен route-options)", i+1, action)
			}
		}
		var cidrs []string
		if err := json.Unmarshal(obj["ip_cidr"], &cidrs); err != nil || len(cidrs) == 0 {
			return nil, fmt.Errorf("правило %d: нужен непустой массив ip_cidr", i+1)
		}
		var target string
		if err := json.Unmarshal(obj["override_address"], &target); err != nil || target == "" {
			return nil, fmt.Errorf("правило %d: нужен override_address", i+1)
		}
		out = append(out, magitrickle.OverrideRule{Sources: cidrs, Target: target})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("пустой список правил")
	}
	return out, nil
}

// groupByID - поиск группы MT по id в снапшоте.
func groupByID(groups []magitrickle.Group, id string) (magitrickle.Group, bool) {
	for _, g := range groups {
		if g.ID == id {
			return g, true
		}
	}
	return magitrickle.Group{}, false
}
