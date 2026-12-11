package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/jarcoal/httpmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The API answers with the caller's own service mapping, keyed by display
// name; the client reduces it to which settings exist and which the user sets.
func TestConnectorSettings(t *testing.T) {
	httpmock.Activate()
	defer httpmock.DeactivateAndReset()
	baseURL := "https://api.test.streamkap.com"
	client := newTestClient(baseURL)

	httpmock.RegisterResponder(http.MethodGet, baseURL+"/sources/connectors?connector_code=sqlserveraws",
		httpmock.NewStringResponder(http.StatusOK, `{"SQL Server": [{"connector": "sqlserveraws", "config": [
			{"name": "connector.class", "user_defined": false},
			{"name": "preserve.debezium.envelope", "user_defined": true}
		]}]}`))
	settings, err := client.ConnectorSettings(context.Background(), "sources", "sqlserveraws")
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"connector.class": false, "preserve.debezium.envelope": true}, settings)

	// A connector the service does not list has no settings to check against.
	httpmock.RegisterResponder(http.MethodGet, baseURL+"/destinations/connectors?connector_code=s3",
		httpmock.NewStringResponder(http.StatusOK, `{}`))
	settings, err = client.ConnectorSettings(context.Background(), "destinations", "s3")
	require.NoError(t, err)
	assert.Nil(t, settings)
}
