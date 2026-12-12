package web

// IP Override (Native Relay, этап 1): правила подмены адресов пула,
// импорт JSON sing-box, статус relay. Правила живут в
// PoolSettings.Override (store), применяются менеджером relay.

import (
	"encoding/json"
	"fmt"
	"net/http"

	"mawg/internal/relay"
	"mawg/internal/store"
)

// poolOverrideGet - GET /api/v1/pools/{name}/override
func (s *Server) poolOverrideGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	pool, ok := s.store.Pool(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	out := map[string]any{"enabled": false, "rules": []store.OverrideRule{}}
	if pool.Settings.Override != nil {
		out["enabled"] = pool.Settings.Override.Enabled
		if pool.Settings.Override.Rules != nil {
			out["rules"] = pool.Settings.Override.Rules
		}
	}
	if s.Relay != nil {
		out["relay"] = s.Relay.Snapshot()
		out["ipv6"] = s.Relay.ProbeV6(name)
	}
	writeJSON(w, http.StatusOK, out)
}

// poolOverridePut - PUT /api/v1/pools/{name}/override
// Тело: {"enabled": bool, "rules": [...]}. Валидация адресов и
// конфликтов между пулами - до сохранения; затем Sync менеджера.
func (s *Server) poolOverridePut(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	pool, ok := s.store.Pool(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Enabled bool                `json:"enabled"`
		Rules   []store.OverrideRule `json:"rules"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, fmt.Errorf("некорректный JSON: %w", err))
		return
	}
	// валидация правил самого пула (CompileRules: адреса, CIDR, цели)
	if _, err := relay.CompileRules(name, req.Rules); err != nil {
		writeErr(w, err)
		return
	}
	// конфликты источников между пулами - до сохранения в store
	if err := s.checkOverrideConflicts(name, req.Rules); err != nil {
		writeErr(w, err)
		return
	}
	settings := pool.Settings
	settings.Override = &store.OverrideSettings{Enabled: req.Enabled, Rules: req.Rules}
	if err := s.store.UpdatePool(name, settings); err != nil {
		writeErr(w, err)
		return
	}
	s.syncRelay(w, name)
}

// poolOverrideImport - POST /api/v1/pools/{name}/override/import
// Тело: JSON sing-box route-options:
// [{"ip_cidr": ["149.154.175.100/32"], "action": "route-options",
//   "override_address": "2001:b28:f23d:f003::a"}]
// Неподдерживаемые параметры не игнорируются молча - отклоняются.
func (s *Server) poolOverrideImport(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	pool, ok := s.store.Pool(name)
	if !ok {
		http.NotFound(w, r)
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
	if _, err := relay.CompileRules(name, rules); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.checkOverrideConflicts(name, rules); err != nil {
		writeErr(w, err)
		return
	}
	settings := pool.Settings
	settings.Override = &store.OverrideSettings{Enabled: true, Rules: rules}
	if err := s.store.UpdatePool(name, settings); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"imported": len(rules)})
	s.syncRelay(w, name)
}

// parseSingboxRules - разбор правил sing-box в модель store.
// Допустимые ключи: ip_cidr, action, override_address; действие -
// только route-options с IPv4/IPv6-целью.
func parseSingboxRules(raw []map[string]json.RawMessage) ([]store.OverrideRule, error) {
	var out []store.OverrideRule
	for i, obj := range raw {
		for key := range obj {
			switch key {
			case "ip_cidr", "action", "override_address":
			default:
				return nil, fmt.Errorf("правило %d: неподдерживаемый параметр %q (импорт sing-box route-options)", i+1, key)
			}
		}
		var action string
		if err := json.Unmarshal(obj["action"], &action); err == nil && action != "" && action != "route-options" {
			return nil, fmt.Errorf("правило %d: действие %q не поддерживается (нужен route-options)", i+1, action)
		}
		var cidrs []string
		if err := json.Unmarshal(obj["ip_cidr"], &cidrs); err != nil || len(cidrs) == 0 {
			return nil, fmt.Errorf("правило %d: нужен непустой массив ip_cidr", i+1)
		}
		var target string
		if err := json.Unmarshal(obj["override_address"], &target); err != nil || target == "" {
			return nil, fmt.Errorf("правило %d: нужен override_address", i+1)
		}
		out = append(out, store.OverrideRule{Sources: cidrs, Target: target})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("пустой список правил")
	}
	return out, nil
}

// poolOverrideProbeV6 - POST /api/v1/pools/{name}/override/probe:
// свежая проверка IPv6-доступности через интерфейс пула.
func (s *Server) poolOverrideProbeV6(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.Relay == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "relay не сконфигурирован"})
		return
	}
	if _, ok := s.store.Pool(name); !ok {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, s.Relay.ProbeV6Fresh(name))
}

// relayStatus - GET /api/v1/relay/status: счётчики и состояние.
func (s *Server) relayStatus(w http.ResponseWriter, r *http.Request) {
	if s.Relay == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "relay не сконфигурирован"})
		return
	}
	writeJSON(w, http.StatusOK, s.Relay.Snapshot())
}

// checkOverrideConflicts - конфликты источника: правила пула name
// (новые) против правил всех остальных пулов.
func (s *Server) checkOverrideConflicts(name string, rules []store.OverrideRule) error {
	pools := map[string][]store.OverrideRule{}
	for _, p := range s.store.Pools() {
		if p.Name == name {
			continue
		}
		if p.Settings.Override != nil {
			pools[p.Name] = p.Settings.Override.Rules
		}
	}
	pools[name] = rules
	return relay.CheckOverrideConflicts(pools)
}

// syncRelay - применить правила менеджером; ошибка применения
// возвращается отдельным полем (правила уже сохранены - UI показывает
// причину рядом с сохранёнными правилами).
func (s *Server) syncRelay(w http.ResponseWriter, name string) {
	if s.Relay == nil {
		return
	}
	if err := s.Relay.Sync(); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"saved": true, "error": err.Error(), "pool": name})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true, "pool": name})
}