package api

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// PlanLookupTimeout bounds a read that only refines a plan: the HTTP client has
// no timeout of its own, and a plan sets no deadline.
const PlanLookupTimeout = 15 * time.Second

// ConnectorSetting is how the caller's service treats one config setting.
type ConnectorSetting struct {
	UserDefined bool // false: Streamkap derives it
	SetOnce     bool // takes its value when the connector is created, and keeps it
}

// ConnectorSettings returns the config settings the caller's service accepts
// for a connector, keyed by API name. entity is "sources" or "destinations". The
// answer is per service: two services can accept different settings for the
// same connector. Nil when the service does not list the connector. The map is
// shared between callers: read it, do not change it.
func (s *streamkapAPI) ConnectorSettings(ctx context.Context, entity, connectorCode string) (map[string]ConnectorSetting, error) {
	cacheKey := entity + "/" + connectorCode
	s.settingsMu.Lock()
	cached, ok := s.settings[cacheKey]
	s.settingsMu.Unlock()
	if ok {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(ctx, PlanLookupTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet, s.cfg.BaseURL+"/"+entity+"/connectors?connector_code="+url.QueryEscape(connectorCode), http.NoBody)
	if err != nil {
		return nil, err
	}
	// Keyed by display name; each entry is one connector's settings.
	var resp map[string][]struct {
		Connector string `json:"connector"`
		Config    []struct {
			Name        string `json:"name"`
			UserDefined bool   `json:"user_defined"`
			SetOnce     bool   `json:"set_once"`
		} `json:"config"`
	}
	// Not retried: the caller only checks keys early and falls back to a
	// warning, so an unreachable API must cost one request, not a backoff. Not
	// cached either: without the answer a plan skips the replacement check, and
	// one failed request must not skip it for every resource.
	if err := s.do(ctx, req, &resp, true); err != nil {
		return nil, err
	}
	var settings map[string]ConnectorSetting
	for _, connectors := range resp {
		for _, connector := range connectors {
			if connector.Connector != connectorCode {
				continue
			}
			settings = make(map[string]ConnectorSetting, len(connector.Config))
			for _, setting := range connector.Config {
				settings[setting.Name] = ConnectorSetting{UserDefined: setting.UserDefined, SetOnce: setting.SetOnce}
			}
		}
	}
	s.settingsMu.Lock()
	if s.settings == nil {
		s.settings = map[string]map[string]ConnectorSetting{}
	}
	s.settings[cacheKey] = settings
	s.settingsMu.Unlock()
	return settings, nil
}
