package api

import (
	"context"
	"net/http"
	"net/url"
)

// ConnectorSettings returns the config settings the caller's service accepts
// for a connector, keyed by API name; the value says whether the user sets it
// (false: Streamkap derives it). entity is "sources" or "destinations". The
// answer is per service: two services can accept different settings for the
// same connector. Nil when the service does not list the connector. The map is
// shared between callers: read it, do not change it.
func (s *streamkapAPI) ConnectorSettings(ctx context.Context, entity, connectorCode string) (map[string]bool, error) {
	cacheKey := entity + "/" + connectorCode
	s.settingsMu.Lock()
	cached, ok := s.settings[cacheKey]
	s.settingsMu.Unlock()
	if ok {
		return cached, nil
	}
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
		} `json:"config"`
	}
	// Not retried: the caller only checks keys early and falls back to a
	// warning, so an unreachable API must cost one request, not a backoff.
	if err := s.do(ctx, req, &resp, true); err != nil {
		return nil, err
	}
	var settings map[string]bool
	for _, connectors := range resp {
		for _, connector := range connectors {
			if connector.Connector != connectorCode {
				continue
			}
			settings = make(map[string]bool, len(connector.Config))
			for _, setting := range connector.Config {
				settings[setting.Name] = setting.UserDefined
			}
		}
	}
	s.settingsMu.Lock()
	if s.settings == nil {
		s.settings = map[string]map[string]bool{}
	}
	s.settings[cacheKey] = settings
	s.settingsMu.Unlock()
	return settings, nil
}
