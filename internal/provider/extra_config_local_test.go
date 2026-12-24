package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/streamkap-com/terraform-provider-streamkap/internal/api"
)

// TestExtraConfigLifecycle runs Terraform against an API that treats config the
// way the backend does: it keeps a key a save omits, clears one sent as null,
// and returns settings of its own beside the user's. Each step's follow-up plan
// must be empty, which is what catches a refresh that drifts.
func TestExtraConfigLifecycle(t *testing.T) {
	const sourceID = "507f1f77bcf86cd799439011"
	var mu sync.Mutex
	stored := map[string]any{}
	var lastSave map[string]any
	save := func(w http.ResponseWriter, r *http.Request) {
		var body api.Source
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode save: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		lastSave = body.Config
		for key, value := range body.Config {
			if value == nil {
				delete(stored, key)
			} else {
				stored[key] = value
			}
		}
	}
	current := func() api.Source {
		config := map[string]any{"connector.class": "io.debezium.connector.sqlserver.SqlServerConnector"}
		for key, value := range stored {
			config[key] = value
		}
		return api.Source{ID: sourceID, Name: "orders", Connector: "sqlserveraws", ConnectorStatus: "Active", Config: config}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/auth/access-token":
			write(api.Token{AccessToken: "local-token", ExpiresIn: 3600})
		case r.Method == http.MethodGet && r.URL.Path == "/sources/connectors":
			write(map[string]any{"SQL Server": []any{map[string]any{
				"connector": "sqlserveraws",
				"config": []any{
					map[string]any{"name": "connector.class", "user_defined": false},
					map[string]any{"name": "preserve.debezium.envelope", "user_defined": true},
					map[string]any{"name": "poll.interval.ms", "user_defined": true},
				},
			}}})
		case r.Method == http.MethodPost && r.URL.Path == "/sources":
			save(w, r)
			write(current())
		case r.Method == http.MethodPut && r.URL.Path == "/sources/"+sourceID:
			save(w, r)
			write(current())
		case r.Method == http.MethodGet && r.URL.Path == "/sources/"+sourceID:
			write(api.GetSourceResponse{Total: 1, Result: []api.Source{current()}})
		case r.Method == http.MethodDelete && r.URL.Path == "/sources/"+sourceID:
			write(map[string]bool{"deleted": true})
		default:
			t.Errorf("unexpected API request %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
			write(map[string]string{"detail": "unexpected request"})
		}
	}))
	defer server.Close()

	config := func(extra string) string {
		return fmt.Sprintf(`provider "streamkap" {
  host      = %q
  client_id = "local-client"
  secret    = "local-secret"
}

resource "streamkap_source_sqlserver" "orders" {
  name                = "orders"
  database_hostname   = "sql.example.com"
  database_user       = "streamkap"
  database_password   = "local-password"
  database_names      = "orders"
  schema_include_list = "dbo"
  table_include_list  = "dbo.orders"
  %s
}
`, server.URL, extra)
	}
	saved := func(check func(config map[string]any) error) resource.TestCheckFunc {
		return func(*terraform.State) error {
			mu.Lock()
			defer mu.Unlock()
			return check(lastSave)
		}
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config(`extra_config = jsonencode({ "preserve.debezium.envelope" = true, "poll.interval.ms" = 250 })`),
				Check: saved(func(sent map[string]any) error {
					if sent["preserve.debezium.envelope"] != true || sent["poll.interval.ms"] != float64(250) {
						return fmt.Errorf("extra settings must be sent with their JSON types, got %#v and %#v",
							sent["preserve.debezium.envelope"], sent["poll.interval.ms"])
					}
					if sent["database.hostname.user.defined"] != "sql.example.com" {
						return fmt.Errorf("typed settings must still be sent, got %#v", sent["database.hostname.user.defined"])
					}
					return nil
				}),
			},
			{
				Config: config(`extra_config = jsonencode({ "preserve.debezium.envelope" = true })`),
				Check: saved(func(sent map[string]any) error {
					if value, present := sent["poll.interval.ms"]; !present || value != nil {
						return fmt.Errorf("the dropped key must be sent as null, got present=%v value=%#v", present, value)
					}
					return nil
				}),
			},
			{
				Config:      config(`extra_config = jsonencode({ "preserve.debezium.envelop" = true })`),
				ExpectError: regexp.MustCompile(`not a setting your Streamkap service accepts`),
			},
			{
				Config:      config(`extra_config = jsonencode({ "database.hostname.user.defined" = "other" })`),
				ExpectError: regexp.MustCompile(`"database_hostname"\s+attribute`),
			},
			{
				ResourceName:            "streamkap_source_sqlserver.orders",
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"extra_config", "database_password"},
			},
			{
				Config: config(""),
				Check: saved(func(sent map[string]any) error {
					if value, present := sent["preserve.debezium.envelope"]; !present || value != nil {
						return fmt.Errorf("removing extra_config must clear its keys, got present=%v value=%#v", present, value)
					}
					return nil
				}),
			},
		},
	})
}
