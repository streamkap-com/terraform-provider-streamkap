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
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/streamkap-com/terraform-provider-streamkap/internal/api"
)

// TestSmtChainLifecycle runs Terraform with smt_chain and extra_config on one
// destination, against an API that treats a chain the way the backend does: it
// keeps the stored chain when a save omits it, removes it for [], drops an
// empty secret, and refuses any chain while the feature is off. Each step's
// follow-up plan must be empty, which is what catches a refresh that drifts.
func TestSmtChainLifecycle(t *testing.T) {
	const destinationID = "507f1f77bcf86cd799439012"
	var mu sync.Mutex
	chainsOn := true
	stored := api.Destination{ID: destinationID, Name: "warehouse", Connector: "postgresql", ConnectorStatus: "Active", Config: map[string]any{}}
	var lastSave api.Destination
	save := func(w http.ResponseWriter, r *http.Request) {
		var body api.Destination
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode save: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body.SmtChain != nil && !chainsOn {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"detail": "SMT chain management is not enabled for this service"})
			return
		}
		lastSave = body
		for key, value := range body.Config {
			if value == nil {
				delete(stored.Config, key)
			} else {
				stored.Config[key] = value
			}
		}
		if body.SmtChain != nil {
			chain := append([]api.SmtChainItem{}, *body.SmtChain...)
			for i := range chain {
				chain[i].ID = fmt.Sprintf("MaskField%d", i+1)
				if chain[i].Config["mask.salt"] == "" {
					delete(chain[i].Config, "mask.salt")
				}
			}
			stored.SmtChain = &chain
		}
		_ = json.NewEncoder(w).Encode(stored)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/auth/access-token":
			write(api.Token{AccessToken: "local-token", ExpiresIn: 3600})
		case r.Method == http.MethodGet && r.URL.Path == "/destinations/connectors":
			write(map[string]any{"PostgreSQL": []any{map[string]any{
				"connector": "postgresql",
				"config":    []any{map[string]any{"name": "variant.only.setting", "user_defined": true}},
			}}})
		case r.Method == http.MethodPost && r.URL.Path == "/destinations",
			r.Method == http.MethodPut && r.URL.Path == "/destinations/"+destinationID:
			save(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/destinations/"+destinationID:
			write(api.GetDestinationResponse{Total: 1, Result: []api.Destination{stored}})
		case r.Method == http.MethodDelete && r.URL.Path == "/destinations/"+destinationID:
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

resource "streamkap_destination_postgresql" "warehouse" {
  name                = "warehouse"
  database_hostname   = "pg.example.com"
  database_database   = "warehouse"
  connection_username = "streamkap"
  connection_password = "local-password"
  table_name_prefix   = "streamkap"
  %s
}
`, server.URL, extra)
	}
	chain := func(char string) string {
		return fmt.Sprintf(`smt_chain = [{
    type          = "mask_field"
    name          = "Hide emails"
    config        = jsonencode({ "fields.include.list" = ["users.email"], "mask.char" = %q })
    secret_config = { "mask.salt" = "" }
  }]
`, char)
	}
	const extraConfig = `extra_config = jsonencode({ "variant.only.setting" = true })`
	saved := func(check func(sent api.Destination) error) resource.TestCheckFunc {
		return func(*terraform.State) error {
			mu.Lock()
			defer mu.Unlock()
			return check(lastSave)
		}
	}
	setChains := func(on bool) func() {
		return func() {
			mu.Lock()
			defer mu.Unlock()
			chainsOn = on
		}
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config(chain("#") + extraConfig),
				Check: saved(func(sent api.Destination) error {
					if sent.SmtChain == nil || len(*sent.SmtChain) != 1 || sent.Config["variant.only.setting"] != true {
						return fmt.Errorf("the chain and the extra setting must both be sent, got %#v and %#v", sent.SmtChain, sent.Config["variant.only.setting"])
					}
					return nil
				}),
			},
			{
				// The feature going off must not block saves that leave the chain alone.
				PreConfig: setChains(false),
				Config:    config(chain("#")),
				Check: saved(func(sent api.Destination) error {
					if value, present := sent.Config["variant.only.setting"]; !present || value != nil || sent.SmtChain != nil {
						return fmt.Errorf("the dropped setting must be cleared and the unchanged chain left out, got %#v and %#v", value, sent.SmtChain)
					}
					return nil
				}),
			},
			{
				Config:      config(chain("?")),
				ExpectError: regexp.MustCompile(`SMT chain management is not enabled for this\s+service`),
			},
			{
				PreConfig: setChains(true),
				Config:    config(""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("streamkap_destination_postgresql.warehouse", plancheck.ResourceActionUpdate),
				}},
				Check: saved(func(sent api.Destination) error {
					if sent.SmtChain == nil || len(*sent.SmtChain) != 0 {
						return fmt.Errorf("removing smt_chain must send [], got %#v", sent.SmtChain)
					}
					return nil
				}),
			},
		},
	})
}
