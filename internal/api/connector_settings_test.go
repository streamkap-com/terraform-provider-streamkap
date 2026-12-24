package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jarcoal/httpmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The API answers with the caller's own service mapping, keyed by display
// name; the client reduces it to which settings exist, which the user sets,
// and which keep the value they were created with.
func TestConnectorSettings(t *testing.T) {
	httpmock.Activate()
	defer httpmock.DeactivateAndReset()
	baseURL := "https://api.test.streamkap.com"
	client := newTestClient(baseURL)

	httpmock.RegisterResponder(http.MethodGet, baseURL+"/sources/connectors?connector_code=sqlserveraws",
		httpmock.NewStringResponder(http.StatusOK, `{"SQL Server": [{"connector": "sqlserveraws", "config": [
			{"name": "connector.class", "user_defined": false},
			{"name": "preserve.debezium.envelope", "user_defined": true, "set_once": true},
			{"name": "poll.interval.ms", "user_defined": true}
		]}]}`))
	settings, err := client.ConnectorSettings(context.Background(), "sources", "sqlserveraws")
	require.NoError(t, err)
	assert.Equal(t, map[string]ConnectorSetting{
		"connector.class":            {},
		"preserve.debezium.envelope": {UserDefined: true, SetOnce: true},
		"poll.interval.ms":           {UserDefined: true},
	}, settings)

	// A connector the service does not list has no settings to check against.
	httpmock.RegisterResponder(http.MethodGet, baseURL+"/destinations/connectors?connector_code=s3",
		httpmock.NewStringResponder(http.StatusOK, `{}`))
	settings, err = client.ConnectorSettings(context.Background(), "destinations", "s3")
	require.NoError(t, err)
	assert.Nil(t, settings)
}

// A plan asks once per resource, so the answer is fetched once per connector;
// and a failing lookup is not retried, because the caller only warns and goes on.
func TestConnectorSettingsIsCachedAndNotRetried(t *testing.T) {
	httpmock.Activate()
	defer httpmock.DeactivateAndReset()
	baseURL := "https://api.test.streamkap.com"
	client := newTestClient(baseURL)

	httpmock.RegisterResponder(http.MethodGet, baseURL+"/sources/connectors?connector_code=mysql",
		httpmock.NewStringResponder(http.StatusOK, `{"MySQL": [{"connector": "mysql", "config": [{"name": "a", "user_defined": true}]}]}`))
	for range 3 {
		settings, err := client.ConnectorSettings(context.Background(), "sources", "mysql")
		require.NoError(t, err)
		assert.Equal(t, map[string]ConnectorSetting{"a": {UserDefined: true}}, settings)
	}
	assert.Equal(t, 1, httpmock.GetCallCountInfo()["GET "+baseURL+"/sources/connectors?connector_code=mysql"])

	httpmock.RegisterResponder(http.MethodGet, baseURL+"/sources/connectors?connector_code=oracle",
		httpmock.NewStringResponder(http.StatusBadGateway, `<html>502 Bad Gateway</html>`))
	_, err := client.ConnectorSettings(context.Background(), "sources", "oracle")
	require.Error(t, err)
	assert.Equal(t, 1, httpmock.GetCallCountInfo()["GET "+baseURL+"/sources/connectors?connector_code=oracle"])
}

// The lookup only feeds an early check, so an API that accepts the request and
// never answers must not hang the plan, which sets no deadline of its own.
func TestConnectorSettingsGivesUpOnAnAPIThatDoesNotAnswer(t *testing.T) {
	httpmock.Activate()
	defer httpmock.DeactivateAndReset()
	baseURL := "https://api.test.streamkap.com"
	client := newTestClient(baseURL)

	var remaining time.Duration
	httpmock.RegisterResponder(http.MethodGet, baseURL+"/sources/connectors?connector_code=mysql",
		func(req *http.Request) (*http.Response, error) {
			if deadline, ok := req.Context().Deadline(); ok {
				remaining = time.Until(deadline)
			}
			return nil, context.DeadlineExceeded
		})
	_, err := client.ConnectorSettings(context.Background(), "sources", "mysql")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Positive(t, remaining, "the request must carry a deadline")
	assert.LessOrEqual(t, remaining, 30*time.Second)
}
