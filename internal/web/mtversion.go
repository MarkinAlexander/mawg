package web

import (
	"context"
	"os"
	"strconv"
	"time"

	"mawg/internal/magitrickle"
	"mawg/internal/mtinstall"
	"mawg/internal/provision"
)

// mtSourcesCapable - понимает ли подключённый MT поле sources. Порядок:
// живой GET /api/v1/version (форк rev5+), фолбэк - configVersion в
// дисковом config.yaml (rev4 в поле: эндпоинта ещё нет, а sources есть).
// Ошибки = не поддерживается: панель прячет режимы источников, а
// policy-эндпоинт отвергает их, чтобы не создавать иллюзию управления.
func (s *Server) mtSourcesCapable(ctx context.Context) bool {
	if v, err := s.mtClient().GetVersion(ctx); err == nil && v != "" {
		return magitrickle.SourcesSupported(v)
	}
	if s.backend == nil {
		return false
	}
	path := s.backend.MTConfigPath()
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return magitrickle.SourcesSupported(magitrickle.ConfigVersion(data))
}

// mtDnsUpstreamsCapable - умеет ли подключённый MT отдавать состояние
// каскада апстримов dns-proxy и принимать правку списка (форк rev8+,
// GET/PUT /api/v1/dns/upstreams). Порядок тот же, что у sources.
func (s *Server) mtDnsUpstreamsCapable(ctx context.Context) bool {
	if v, err := s.mtClient().GetVersion(ctx); err == nil && v != "" {
		return magitrickle.DnsUpstreamsSupported(v)
	}
	if s.backend == nil {
		return false
	}
	path := s.backend.MTConfigPath()
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return magitrickle.DnsUpstreamsSupported(magitrickle.ConfigVersion(data))
}

// mtDohUpstreamsCapable - умеет ли подключённый MT зашифрованные апстримы
// каскада (форк rev11+, DoT tls:// и DoH https://). Порядок тот же, что
// у sources.
func (s *Server) mtDohUpstreamsCapable(ctx context.Context) bool {
	if v, err := s.mtClient().GetVersion(ctx); err == nil && v != "" {
		return magitrickle.DohUpstreamsSupported(v)
	}
	if s.backend == nil {
		return false
	}
	path := s.backend.MTConfigPath()
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return magitrickle.DohUpstreamsSupported(magitrickle.ConfigVersion(data))
}

// mtDnsHealthCapable - умеет ли подключённый MT правку политики зондов
// каскада (форк rev14+, health в PUT /api/v1/dns/upstreams). Порядок тот
// же, что у sources.
func (s *Server) mtDnsHealthCapable(ctx context.Context) bool {
	if v, err := s.mtClient().GetVersion(ctx); err == nil && v != "" {
		return magitrickle.DnsHealthSupported(v)
	}
	if s.backend == nil {
		return false
	}
	path := s.backend.MTConfigPath()
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return magitrickle.DnsHealthSupported(magitrickle.ConfigVersion(data))
}

// mtDnsZonesCapable - умеет ли подключённый MT зонный DNS (форк rev13+,
// GET/PUT /api/v1/dns/zones). Порядок тот же, что у sources.
// mtDnsHostsCapable - форк умеет статические hosts (rev21+): имена,
// на которые dns-proxy отвечает сам, мимо апстримов и AAAA-фильтра.
func (s *Server) mtDnsHostsCapable(ctx context.Context) bool {
	if v, err := s.mtClient().GetVersion(ctx); err == nil && v != "" {
		return magitrickle.DnsHostsSupported(v)
	}
	return false
}

// mtLogLevelCapable - форк умеет смену уровня лога на лету (rev22+):
// GET/PUT /api/v1/app/loglevel, кноб «Уровень лога MT» в панели.
func (s *Server) mtLogLevelCapable(ctx context.Context) bool {
	if v, err := s.mtClient().GetVersion(ctx); err == nil && v != "" {
		return magitrickle.MtLogLevelSupported(v)
	}
	return false
}

// mtLocalOnlyCapable - форк понимает localOnly у группы (rev23+):
// OUTPUT-прыжок условный, «вся локалка» не захватывает трафик роутера.
// Порядок тот же, что у sources (фолбэк на configVersion дискового
// конфига). Для UI: оговорка в подсказке режима снимается.
func (s *Server) mtLocalOnlyCapable(ctx context.Context) bool {
	if v, err := s.mtClient().GetVersion(ctx); err == nil && v != "" {
		return magitrickle.LocalOnlySupported(v)
	}
	if s.backend == nil {
		return false
	}
	path := s.backend.MTConfigPath()
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return magitrickle.LocalOnlySupported(magitrickle.ConfigVersion(data))
}

func (s *Server) mtDnsZonesCapable(ctx context.Context) bool {
	if v, err := s.mtClient().GetVersion(ctx); err == nil && v != "" {
		return magitrickle.DnsZonesSupported(v)
	}
	if s.backend == nil {
		return false
	}
	path := s.backend.MTConfigPath()
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return magitrickle.DnsZonesSupported(magitrickle.ConfigVersion(data))
}

// mtOrderPriorityCapable - форк делает порядок групп приоритетом
// (rev25+: терминальный RETURN после MARK, порядок джампов = конфиг).
// Порядок тот же, что у localOnly (фолбэк на configVersion дискового
// конфига). Только при этом mawg поднимает устройства/служебные наверх:
// на старых ревизиях выигрывает нижняя группа, и подъём сломал бы
// устройство-целиком и DNS-каскад.
func (s *Server) mtOrderPriorityCapable(ctx context.Context) bool {
	if v, err := s.mtClient().GetVersion(ctx); err == nil && v != "" {
		return magitrickle.OrderPrioritySupported(v)
	}
	if s.backend == nil {
		return false
	}
	path := s.backend.MTConfigPath()
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return magitrickle.OrderPrioritySupported(magitrickle.ConfigVersion(data))
}

// mtOverrideCapable - форк исполняет IP Override группы (rev27+: модель
// Group.IpOverride, REDIRECT-перехват в цепочках групп, Native Relay,
// GET /api/v1/relay/status). Порядок тот же, что у orderPriority
// (фолбэк на configVersion дискового конфига). До rev27 endpoints
// отвечают 409, а UI не показывает функцию и не отправляет поле
// ipOverride в PUT группы (§15 ТЗ переноса).
func (s *Server) mtOverrideCapable(ctx context.Context) bool {
	return magitrickle.IpOverrideSupported(s.mtRealVersion(ctx))
}

// mtRealVersion - версия РАБОТАЮЩЕГО бинаря MagiTrickle, а не opkg-пакета:
// наш форк ставится поверх апстримного пакета, и «0.8.2-1» ничего не
// говорит о ревизии. Порядок: живой GET /api/v1/version (форк rev5+),
// затем configVersion дискового config.yaml (строку пишет бинарник,
// последним сохранявший конфиг - rev3+).
func (s *Server) mtRealVersion(ctx context.Context) string {
	if v, err := s.mtClient().GetVersion(ctx); err == nil && v != "" {
		return v
	}
	if s.backend == nil {
		return ""
	}
	path := s.backend.MTConfigPath()
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return magitrickle.ConfigVersion(data)
}

// mtLatestRelease - последний релиз mawg-форка MT для кнопки «обновить»
// (кэш 10 минут; оффлайн/ошибка = nil, кнопки не будет). Подмена для тестов.
var mtLatestRelease = func(ctx context.Context) *mtinstall.Release {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rel, err := mtinstall.LatestRelease(cctx)
	if err != nil {
		return nil
	}
	return rel
}

// enrichMagitrickleVersion - в системной проверке показываем ревизию
// бинаря, а не пакета: «0.8.2-rev4-mawgfix2 (пакет 0.8.2-1)» сразу видно,
// что стоит форк. Ревизию не определили - честная пометка. Стоит апстримный
// бинарь (без rev) - предлагаем обновление до mawg-форка пакетом из релиза.
// Форк старше последнего релиза - кнопка «обновить до revN» (слово
// владельца 2026-10-18: «тут тоже нельзя обновить MT с гитхаба»).
func (s *Server) enrichMagitrickleVersion(items []provision.Item) {
	latestRev := 0
	if rel := mtLatestRelease(context.Background()); rel != nil {
		latestRev = magitrickle.RevOf(rel.TagName)
	}
	for i := range items {
		if items[i].ID != "magitrickle" || !items[i].Installed {
			continue
		}
		pkg := items[i].Version
		if v := s.mtRealVersion(context.Background()); v != "" {
			if pkg != "" && pkg != v {
				items[i].Version = v + " (пакет " + pkg + ")"
			} else {
				items[i].Version = v
			}
			cur := magitrickle.RevOf(v)
			switch {
			case cur == 0:
				items[i].Action = provision.MtForkAction
				items[i].ActionLabel = "обновить до mawg-форка"
				items[i].Confirm = "Стоит MagiTrickle без ревизии форка (" + v + "): источники групп и API каскада DNS недоступны. mawg установит пакет mawg-форка из релиза GitHub штатным менеджером пакетов; конфиг сохраняется, группы перезапустятся."
			case latestRev > cur:
				items[i].Action = provision.MtForkAction
				items[i].ActionLabel = "обновить до rev" + strconv.Itoa(latestRev)
				items[i].Confirm = "Вышел релиз mawg-форка rev" + strconv.Itoa(latestRev) + " (установлена rev" + strconv.Itoa(cur) + "). mawg скачает пакет из GitHub и обновит штатным менеджером пакетов; конфиг и группы сохраняются, служба перезапустится."
			}
		} else {
			items[i].Note = "показана версия пакета; ревизия бинаря не определена (конфиг ещё не сохранялся этим бинарем)"
		}
	}
}
