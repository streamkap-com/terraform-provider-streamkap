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
// same connector. Nil when the service does not list the connector.
func (s *streamkapAPI) ConnectorSettings(ctx context.Context, entity, connectorCode string) (map[string]bool, error) {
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
	if err := s.doRequest(ctx, req, &resp); err != nil {
		return nil, err
	}
	for _, connectors := range resp {
		for _, connector := range connectors {
			if connector.Connector != connectorCode {
				continue
			}
			settings := make(map[string]bool, len(connector.Config))
			for _, setting := range connector.Config {
				settings[setting.Name] = setting.UserDefined
			}
			return settings, nil
		}
	}
	return nil, nil
}
