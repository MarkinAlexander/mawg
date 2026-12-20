package web

import (
	"mawg/internal/magitrickle"
	"mawg/internal/rotator"
)

// tgViews - снимок чекера Telegram по группам (адреса DC в правилах):
// карточка группы и строка набора читают одно и то же. До первого тика
// домашки состояния нет - панель чип не показывает.
func (s *Server) tgViews(groups []magitrickle.Group) map[string]rotator.TGGroupView {
	if s.engine == nil {
		return nil
	}
	return s.engine.TGViews(groups, s.store.Bundles())
}
