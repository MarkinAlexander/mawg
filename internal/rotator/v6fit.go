package rotator

import "mawg/internal/magitrickle"

// v6Fit - готовность устройства служить v6-целям группы (слово владельца
// 17.12.2026: переключение с учётом v6). ready - рабочий v6; broken -
// доказанно без рабочего v6 (привязка группы умрёт); noData - статуса
// нет (нет снапшота маршрутов, проба считается) - решение принимать
// нельзя.
type v6Fit int

const (
	v6Ready v6Fit = iota
	v6Broken
	v6NoData
)

func (e *Engine) v6FitOf(device string, g magitrickle.Group) v6Fit {
	switch e.ipv6GroupStatus(device, g) {
	case IPv6StatusOK:
		return v6Ready
	case IPv6StatusNotConfigured, IPv6StatusNoRoute, IPv6StatusUnreachable:
		return v6Broken
	default:
		return v6NoData
	}
}

// v6Failover - решение о переводе группы с умершего места на кандидата:
// ready - перевод; broken - перевод последним шансом (живой v4 для
// остальных подсетей лучше мёртвого туннеля, привязка при этом
// деактивируется); noData - группу не трогаем.
func (e *Engine) v6Failover(device string, g magitrickle.Group) (move, lastChance bool) {
	switch e.v6FitOf(device, g) {
	case v6Ready:
		return true, false
	case v6Broken:
		return true, true
	default:
		return false, false
	}
}

// v6Restore - решение о возврате группы на исходное устройство с текущего
// места: исходник без рабочего v6 ждёт, пока текущее место держит
// привязку; если и там доказанно без v6 - возвращать нечего терять.
func (e *Engine) v6Restore(target, cur string, g magitrickle.Group) (move, lastChance bool) {
	switch e.v6FitOf(target, g) {
	case v6Ready:
		return true, false
	case v6Broken:
		if e.v6FitOf(cur, g) == v6Broken {
			return true, true
		}
		return false, false
	default:
		return false, false
	}
}

// logLastChance - событие о переводе, деактивировавшем привязку.
func (e *Engine) logLastChance(pool, device string, g magitrickle.Group) {
	e.store.LogEvent(pool, "policy", "группа "+g.Name+" ("+g.ID+") переведена на "+device+" последним шансом: интерфейс без рабочего IPv6, привязка деактивирована (IPv4 only)")
}

// bundleFit - готовность устройства для набора целиком: набор
// переключает все свои группы разом, решает худший статус по группам
// набора.
func (e *Engine) bundleFit(device string, ids map[string]bool, groups []magitrickle.Group) v6Fit {
	fit := v6Ready
	for i := range groups {
		if !ids[groups[i].ID] {
			continue
		}
		switch f := e.v6FitOf(device, groups[i]); f {
		case v6NoData:
			return v6NoData
		case v6Broken:
			fit = v6Broken
		}
	}
	return fit
}

// v6FitRank - порядок предпочтения кандидатов: сначала v6-готовые,
// затем v4-only (последний шанс), затем неизвестные.
func v6FitRank(f v6Fit) int {
	switch f {
	case v6Ready:
		return 0
	case v6Broken:
		return 1
	default:
		return 2
	}
}
