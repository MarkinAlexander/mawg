package web

// Лестница приоритетов групп на форке rev25+ (кейс Никиты 08.12: warp
// внизу списка перебивал геоблок сверху - «порядок идёт приоритетом» на
// деле работал задом наперёд и плыл после каждой правки группы). Записи
// списка уже пересортированы клиентом (OrderPriorityActive); этот цикл -
// страховка: раз в минуту сверяет ЖИВОЙ порядок MT с лестницей и
// поднимает просевшее (обновление MT до rev25 на установке, где группы
// сложились исторически; правки из родной UI MT).

import (
	"context"
	"time"

	"mawg/internal/magitrickle"
)

const mtOrderCheckInterval = time.Minute

// MtOrderPriorityCapable - экспорт обёртки детекта для wired-хука
// клиента (main.go: OrderPriorityActive).
func (s *Server) MtOrderPriorityCapable(ctx context.Context) bool {
	return s.mtOrderPriorityCapable(ctx)
}

// MtGroupOrderLoop - периодическая сверка порядка групп с лестницей
// приоритетов. Черновик (114-док) активен - не пишем: правки копятся
// локально, применение пересортирует само.
func (s *Server) MtGroupOrderLoop(ctx context.Context) {
	ticker := time.NewTicker(mtOrderCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.mtGroupOrderCheck(ctx)
		}
	}
}

func (s *Server) mtGroupOrderCheck(ctx context.Context) {
	// гейт обязателен: на rev24- и апстриме выигрывает НИЖНЯЯ группа -
	// подъём устройств/служебных наверх перевернёт семантику
	if s.engine == nil || !s.autoSaveOn() || !s.mtOrderPriorityCapable(ctx) {
		return
	}
	hoisted := false
	err := s.mtApplyGroups(ctx, func(groups []magitrickle.Group) bool {
		ordered := magitrickle.GroupsPriorityOrder(groups)
		if len(ordered) != len(groups) {
			return false
		}
		for i := range ordered {
			if ordered[i].ID != groups[i].ID {
				hoisted = true
				break
			}
		}
		if !hoisted {
			return false
		}
		copy(groups, ordered)
		return true
	})
	if err != nil {
		return
	}
	if hoisted {
		s.store.LogEvent("rules", "magitrickle",
			"порядок групп приведён к приоритету: устройства целиком, служебные DNS, затем ваши группы сверху вниз (форк rev25+)")
	}
}
