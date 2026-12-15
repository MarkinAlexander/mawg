package warp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"mawg/internal/wgconf"
)

// retryWait - пауза перед ретраем после 429/5xx (var: тесты укорачивают).
var retryWait = 3 * time.Second

// GenerateOne - одна генерация: локальная пара ключей -> регистрация
// устройства (один ретрай на 429/5xx - Cloudflare рейт-лимитит, честная
// ошибка после второй попытки) -> текст конфига + разобранная форма.
// Device возвращается для реестра регистраций (id/токен, без приватного
// ключа); приватный ключ живёт только внутри конфига.
func GenerateOne(ctx context.Context, c *Client, endpoint string, allowedIPs []string) (wgconf.NamedConfig, *Device, error) {
	private, public, err := GenerateKeys()
	if err != nil {
		return wgconf.NamedConfig{}, nil, err
	}
	dev, err := c.Register(ctx, public)
	if err != nil {
		var se *StatusError
		if errors.As(err, &se) {
			select {
			case <-ctx.Done():
				return wgconf.NamedConfig{}, nil, ctx.Err()
			case <-time.After(retryWait):
			}
			dev, err = c.Register(ctx, public)
		}
		if err != nil {
			return wgconf.NamedConfig{}, nil, err
		}
	}
	addressV6 := strings.TrimSpace(dev.AddressV6)
	if addressV6 == "" {
		return wgconf.NamedConfig{}, nil, errors.New("Cloudflare не выдал IPv6-адрес WARP; конфиг не создан")
	}
	ep := endpoint
	if ep == "" {
		ep = dev.PeerEndpoint // из ответа: engage.cloudflareclient.com:2408
	}
	if err := ValidEndpoint(ep); err != nil {
		return wgconf.NamedConfig{}, nil, fmt.Errorf("эндпоинт %q не годится: %v", ep, err)
	}
	// Слово владельца (2026-10-19, финальное): «суть в обфускации, чтобы
	// там было АВГ» - конфиг в пуле сразу с полями AWG 2.0 (уровень
	// awg2): прозрачная обфускация warp-generator/LxBox + I1/I2 SIP-пара.
	// Чистый WG-вариант для скачивания выводится StripAWGParams'ом.
	// WARP-конфиг создаётся только если Cloudflare выдал IPv6; для полного
	// туннеля этот адрес дополняется ::/0 в AllowedIPs.
	raw := WithAWGFields(BuildConfig(private, dev.AddressV4, addressV6, dev.PeerPublic, ep, allowedIPs))
	cfg, err := wgconf.Parse(raw)
	if err != nil {
		return wgconf.NamedConfig{}, nil, fmt.Errorf("собранный конфиг не прошёл разбор: %v", err)
	}
	if cfg.FirstIPv6() == "" {
		return wgconf.NamedConfig{}, nil, errors.New("Cloudflare не выдал корректный IPv6-адрес WARP; конфиг не создан")
	}
	return wgconf.NamedConfig{
		OriginalName: "WARP " + ep,
		Raw:          raw,
		Config:       cfg,
	}, dev, nil
}
