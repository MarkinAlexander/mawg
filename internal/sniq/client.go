package sniq

// Клиент API демона sniq (126-док, этап 4): пассивный сниффер SNI/QUIC/Host
// держит таблицу «имя -> адрес» в RAM и отдаёт её HTTP JSON на 127.0.0.1:8096.
// Регулярки движок не умеет сознательно - имена к mawg, матчит он сам.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

func New(url, token string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(strings.TrimSpace(url), "/"),
		Token:   strings.TrimSpace(token),
		HTTP:    &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *Client) call(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("sniq %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	// полный дамп большой таблицы - единственный тяжёлый ответ (раз в рестарт),
	// потолок на случай безумного serialized-JSON
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out)
}

// Healthz - жив ли демон; /healthz в sniq без авторизации (проверяется до
// токена), но лишний заголовок не мешает.
func (c *Client) Healthz(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/healthz", nil)
	if err != nil {
		return false
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 256))
	return resp.StatusCode == http.StatusOK
}

func (c *Client) Version(ctx context.Context) (string, error) {
	var out struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := c.call(ctx, "/api/v1/version", &out); err != nil {
		return "", err
	}
	return out.Version, nil
}

// Stats - счётчики демона для карточки «Система»: память таблицы и потоков
// (хозяин просил видеть, что в RAM демон не растёт), размеры, дропы ядра.
type Stats struct {
	Version      string `json:"version"`
	UptimeS      int64  `json:"uptime_s"`
	Packets      int64  `json:"packets"`
	KernelDrops  int64  `json:"kernel_drops"`
	Observations int64  `json:"observations"`
	Table        struct {
		Names     int64 `json:"names"`
		Addresses int64 `json:"addresses"`
		Memory    int64 `json:"memory"`
	} `json:"table"`
	Flows struct {
		Memory int64 `json:"memory"`
	} `json:"flows"`
}

func (c *Client) Stats(ctx context.Context) (*Stats, error) {
	var out Stats
	if err := c.call(ctx, "/api/v1/stats", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

type DumpEntry struct {
	Name     string `json:"name"`
	IP       string `json:"ip"`
	CIDR     string `json:"cidr"`
	Family   int    `json:"family"`
	LastSeen int64  `json:"last_seen"`
}

type Dump struct {
	Epoch   uint32      `json:"epoch"`
	Seq     uint64      `json:"seq"`
	Full    bool        `json:"full"`
	Entries []DumpEntry `json:"entries"`
}

// Dump - дельта изменений с курсора (since/epoch); рестарт демона или лаг
// больше кольца (4096) отдаёт full=true со срезом всей таблицы - клиент
// пересобирает состояние. family=4: весь mawg v4 (BuildRules, резолвы),
// v6-адреса в группы не носим.
func (c *Client) Dump(ctx context.Context, since uint64, epoch uint32) (*Dump, error) {
	var out Dump
	path := "/api/v1/dump?family=4&since=" + strconv.FormatUint(since, 10) + "&epoch=" + strconv.FormatUint(uint64(epoch), 10)
	if err := c.call(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
