package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestApplyAPIFormContract(t *testing.T) {
	config := &ConnectorConfig{Config: []ConfigEntry{
		{Name: "resources", UserDefined: true, Value: ValueObject{Control: "multi-select", Default: []any{"Account"}, RawValues: []any{"Account"}}},
		{Name: "client_id", UserDefined: true, Value: ValueObject{Control: "string"}},
		{Name: "refresh_token", UserDefined: true, Value: ValueObject{Control: "password"}},
	}}
	form := `{"json_schema":{"required":["resources","client_id"],"properties":{"resources":{"type":"array","items":{"type":"string"}},"client_id":{"type":"string"},"auth_mode":{"type":"string","default":"service"},"refresh_token":{"type":"string"}}},"ui_schema":{"elements":[{"type":"Control","scope":"#/properties/resources"},{"type":"Control","scope":"#/properties/client_id","rule":{"effect":"SHOW","condition":{"scope":"#/properties/auth_mode","schema":{"const":"service"}}}},{"type":"Control","scope":"#/properties/refresh_token","rule":{"effect":"HIDE","condition":{"scope":"#/properties/auth_mode","schema":{}}}}]}}`
	form = strings.Replace(form, `"type":"array"`, `"type":"array","minItems":1`, 1)
	path := filepath.Join(t.TempDir(), "form.schema.json")
	if err := os.WriteFile(path, []byte(form), 0644); err != nil {
		t.Fatal(err)
	}
	if err := applyAPIFormContract(config, "vendor", path); err != nil {
		t.Fatal(err)
	}
	resources, clientID, refreshToken := config.Config[0], config.Config[1], config.Config[2]
	if !resources.IsRequired() || resources.HasDefault() || len(resources.Value.RawValues) != 0 {
		t.Errorf("resources must be required without a UI prefill or exhaustive choice list: %#v", resources)
	}
	if resources.APIFormMinItems != 1 {
		t.Errorf("resources minimum = %d, want 1", resources.APIFormMinItems)
	}
	field := NewGenerator(t.TempDir(), "source").entryToFieldData(&resources)
	if !field.HasValidators || field.Validators != "listvalidator.SizeAtLeast(1)" {
		t.Errorf("resources validators = %q, want list size minimum", field.Validators)
	}
	if !strings.Contains(field.Description, "Requires at least one item.") {
		t.Errorf("resources description omits minimum: %q", field.Description)
	}
	if clientID.IsRequired() {
		t.Error("mode-dependent credential must not be unconditionally required")
	}
	credential := NewGenerator(t.TempDir(), "source").entryToFieldData(&clientID)
	if credential.Required || !credential.Optional || !credential.Computed || !credential.NeedsPlanMod {
		t.Errorf("mode-dependent credential must be Optional+Computed with UseStateForUnknown: %#v", credential)
	}
	if len(config.APIConditions) != 1 || !reflect.DeepEqual(config.APIConditions[0], APICondition{Field: "client_id", ConditionField: "auth_mode", ConditionValues: []string{"service"}, ConditionDefault: "service", Required: true}) {
		t.Errorf("conditions = %#v", config.APIConditions)
	}
	if refreshToken.UserDefined {
		t.Error("hidden system-managed credential must not be configured in Terraform")
	}
	if config.APIAuthModeField != "auth_mode" {
		t.Errorf("the form's auth mode selector must reach the generated contract, got %q", config.APIAuthModeField)
	}
}

func TestApplyAPIFormContractRequiresForm(t *testing.T) {
	config := &ConnectorConfig{Config: []ConfigEntry{{Name: "token", UserDefined: true}}}
	if err := applyAPIFormContract(config, "vendor", filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("missing API source form must fail generation")
	}
}

func writeForm(t *testing.T, form string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "form.schema.json")
	if err := os.WriteFile(path, []byte(form), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A HIDE rule names the modes a field is absent from; the field is shown, and
// required, for every other value of the condition field.
func TestApplyAPIFormContractInvertsConditionalHide(t *testing.T) {
	config := &ConnectorConfig{DisplayName: "Vendor", Config: []ConfigEntry{
		{Name: "auth_mode", UserDefined: true, Value: ValueObject{Control: "one-select"}},
		{Name: "client_id", UserDefined: true, Value: ValueObject{Control: "string"}},
		{Name: "refresh_token", UserDefined: true, Value: ValueObject{Control: "password"}},
		{Name: "key", UserDefined: true, Value: ValueObject{Control: "password"}},
		{Name: "system", UserDefined: true, Value: ValueObject{Control: "password"}},
		{Name: "window", UserDefined: true, Value: ValueObject{Control: "number"}},
	}}
	path := writeForm(t, `{"oauth_flows":[{"auth_mode":"oauth","environments":[],"client_fields":["client_id","refresh_token"]}],"json_schema":{"required":["client_id","refresh_token","key"],"properties":{
		"auth_mode":{"type":"string","enum":["oauth","key","refresh"],"default":"key"},
		"client_id":{"type":"string"},"refresh_token":{"type":"string"},"key":{"type":"string"},"system":{"type":"string"},
		"window":{"type":"integer","minimum":1,"maximum":90,"default":30}}},
		"ui_schema":{"elements":[
		{"type":"Control","scope":"#/properties/client_id","rule":{"effect":"HIDE","condition":{"scope":"#/properties/auth_mode","schema":{"const":"key"}}}},
		{"type":"Control","scope":"#/properties/refresh_token","rule":{"effect":"SHOW","condition":{"scope":"#/properties/auth_mode","schema":{"enum":["refresh"]}}}},
		{"type":"Control","scope":"#/properties/key","rule":{"effect":"HIDE","condition":{"scope":"#/properties/auth_mode","schema":{"enum":["oauth","refresh"]}}}},
		{"type":"Control","scope":"#/properties/system","rule":{"effect":"HIDE","condition":{"scope":"#/properties/auth_mode","schema":{}}}}]}}`)
	if err := applyAPIFormContract(config, "vendor", path); err != nil {
		t.Fatal(err)
	}
	want := []APICondition{
		{Field: "client_id", ConditionField: "auth_mode", ConditionValues: []string{"oauth", "refresh"}, ConditionDefault: "key", Required: true},
		{Field: "refresh_token", ConditionField: "auth_mode", ConditionValues: []string{"refresh"}, ConditionDefault: "key", Required: true},
		{Field: "key", ConditionField: "auth_mode", ConditionValues: []string{"key"}, ConditionDefault: "key", Required: true},
	}
	if !reflect.DeepEqual(config.APIConditions, want) {
		t.Errorf("conditions = %#v, want %#v", config.APIConditions, want)
	}
	if !config.Config[1].UserDefined || !config.Config[1].APIFormShow || config.Config[1].IsRequired() {
		t.Errorf("a field hidden in one mode must stay configurable and conditional: %#v", config.Config[1])
	}
	if config.Config[4].UserDefined {
		t.Error("a field hidden in every mode must not be configurable")
	}
	if !reflect.DeepEqual(config.APIOAuth, APIOAuth{AuthModeField: "auth_mode", AuthModeDefault: "key", Flows: []APIOAuthFlow{{AuthModeValue: "oauth", ConnectCommand: "`streamkap sources start-source-oauth-connect vendor --body <file>`, the file holding your OAuth client's client_id and refresh_token as JSON"}}}) {
		t.Errorf("oauth = %#v", config.APIOAuth)
	}
	grant := config.GetEntryByName(oauthGrantField)
	if grant == nil || !grant.UserDefined || !grant.Encrypt || grant.IsRequired() || !grant.APIFormShow {
		t.Fatalf("OAuth vendors need an optional, sensitive grant handoff field: %#v", grant)
	}
	g := NewGenerator(t.TempDir(), "source")
	g.apiSource = true
	window := g.entryToFieldData(&config.Config[5])
	if window.Validators != "int64validator.Between(1, 90)" {
		t.Errorf("form minimum/maximum must bound the number input: %q", window.Validators)
	}
}

func TestApplyAPIFormContractOAuthOnlyVendor(t *testing.T) {
	config := &ConnectorConfig{DisplayName: "Vendor", Config: []ConfigEntry{
		{Name: "subdomain", UserDefined: true, Value: ValueObject{Control: "string"}},
	}}
	path := writeForm(t, `{"oauth_flows":[{"auth_mode":null,"host_field":"subdomain"}],"json_schema":{"required":["subdomain"],"properties":{"subdomain":{"type":"string"}}},"ui_schema":{"elements":[]}}`)
	if err := applyAPIFormContract(config, "vendor", path); err != nil {
		t.Fatal(err)
	}
	want := APIOAuth{HostField: "subdomain", Flows: []APIOAuthFlow{{ConnectCommand: "`streamkap sources start-source-oauth-connect vendor --environment <subdomain>`"}}}
	if !reflect.DeepEqual(config.APIOAuth, want) {
		t.Errorf("a vendor without auth_mode signs in only through OAuth, on the host the grant is for: %#v", config.APIOAuth)
	}
	if config.APIAuthModeField != "" {
		t.Errorf("a vendor with one way to sign in has no auth mode field, got %q", config.APIAuthModeField)
	}
}

func TestApplyAPIFormContractRejectsUnsupportedRules(t *testing.T) {
	for name, form := range map[string]string{
		"oauth flow for a mode not offered": `{"oauth_flows":[{"auth_mode":"oauth"}],"json_schema":{"properties":{"auth_mode":{"type":"string","enum":["token"]},"token":{"type":"string"}}},"ui_schema":{}}`,
		"hide against an open value":        `{"json_schema":{"properties":{"region":{"type":"string"},"token":{"type":"string"}}},"ui_schema":{"elements":[{"type":"Control","scope":"#/properties/token","rule":{"effect":"HIDE","condition":{"scope":"#/properties/region","schema":{"const":"eu"}}}}]}}`,
		"unknown condition keyword":         `{"json_schema":{"properties":{"auth_mode":{"type":"string","enum":["a","b"]},"token":{"type":"string"}}},"ui_schema":{"elements":[{"type":"Control","scope":"#/properties/token","rule":{"effect":"SHOW","condition":{"scope":"#/properties/auth_mode","schema":{"pattern":"a"}}}}]}}`,
		"show on an undeclared field":       `{"json_schema":{"properties":{"token":{"type":"string"}}},"ui_schema":{"elements":[{"type":"Control","scope":"#/properties/token","rule":{"effect":"SHOW","condition":{"scope":"#/properties/auth_mode","schema":{"const":"token"}}}}]}}`,
		"rule on a layout":                  `{"json_schema":{"properties":{"auth_mode":{"type":"string","enum":["a","b"]},"token":{"type":"string"}}},"ui_schema":{"elements":[{"type":"Group","rule":{"effect":"SHOW","condition":{"scope":"#/properties/auth_mode","schema":{"const":"a"}}},"elements":[{"type":"Control","scope":"#/properties/token"}]}]}}`,
		"secret shown by another field":     `{"json_schema":{"properties":{"auth_type":{"type":"string","enum":["a","b"]},"token":{"type":"string"}}},"ui_schema":{"elements":[{"type":"Control","scope":"#/properties/token","rule":{"effect":"SHOW","condition":{"scope":"#/properties/auth_type","schema":{"const":"a"}}}}]}}`,
		"two rules on one field":            `{"json_schema":{"properties":{"auth_mode":{"type":"string","enum":["a","b"]},"token":{"type":"string"}}},"ui_schema":{"elements":[{"type":"Control","scope":"#/properties/token","rule":{"effect":"SHOW","condition":{"scope":"#/properties/auth_mode","schema":{"const":"a"}}}},{"type":"Control","scope":"#/properties/token","rule":{"effect":"SHOW","condition":{"scope":"#/properties/auth_mode","schema":{"const":"b"}}}}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			config := &ConnectorConfig{Config: []ConfigEntry{{Name: "token", UserDefined: true, Value: ValueObject{Control: "password"}}}}
			if err := applyAPIFormContract(config, "vendor", writeForm(t, form)); err == nil {
				t.Fatal("generation must stop on a form rule it cannot express")
			}
		})
	}
}

// The artifacts describe a deployment that provisions Connect. Where that is
// the default mode, a deployment without Connect serves another default, so
// the generated auth_mode has none and must be set.
func TestApplyAPIFormContractRequiresAuthModeDefaultingToOAuth(t *testing.T) {
	config := &ConnectorConfig{Config: []ConfigEntry{
		{Name: "auth_mode", UserDefined: true, Value: ValueObject{Control: "one-select", Default: "oauth"}},
		{Name: "key", UserDefined: true, Value: ValueObject{Control: "password"}},
	}}
	path := writeForm(t, `{"oauth_flows":[{"auth_mode":"oauth"}],"json_schema":{"required":["key"],"properties":{"auth_mode":{"type":"string","enum":["oauth","key"],"default":"oauth"},"key":{"type":"string"}}},
		"ui_schema":{"elements":[{"type":"Control","scope":"#/properties/key","rule":{"effect":"SHOW","condition":{"scope":"#/properties/auth_mode","schema":{"const":"key"}}}}]}}`)
	if err := applyAPIFormContract(config, "vendor", path); err != nil {
		t.Fatal(err)
	}
	mode := config.Config[0]
	if !mode.IsRequired() || mode.HasDefault() || config.APIOAuth.AuthModeDefault != "" || config.APIConditions[0].ConditionDefault != "" {
		t.Errorf("auth_mode must be required with no default: %#v %#v %#v", mode, config.APIOAuth, config.APIConditions)
	}
}

// Each Connect flow names the auth mode it signs in, whatever that mode is
// called; a vendor with several names the one to start on the command.
func TestApplyAPIFormContractConnectFlows(t *testing.T) {
	config := &ConnectorConfig{DisplayName: "Vendor", Config: []ConfigEntry{
		{Name: "auth_mode", UserDefined: true, Value: ValueObject{Control: "one-select"}},
	}}
	path := writeForm(t, `{"oauth_flows":[{"auth_mode":"streamkap_app","environments":[{"key":"google"}],"picker":{"developer_key":null,"app_id":null}},{"auth_mode":"oauth","client_fields":["client_id","client_secret"]}],
		"json_schema":{"properties":{"auth_mode":{"type":"string","enum":["streamkap_app","service_account","oauth"],"default":"service_account"}}},"ui_schema":{}}`)
	if err := applyAPIFormContract(config, "vendor", path); err != nil {
		t.Fatal(err)
	}
	want := APIOAuth{AuthModeField: "auth_mode", AuthModeDefault: "service_account", Flows: []APIOAuthFlow{
		{AuthModeValue: "streamkap_app", BrowserPicker: true},
		{AuthModeValue: "oauth", ConnectCommand: "`streamkap sources start-source-oauth-connect vendor --auth-mode oauth --body <file>`, the file holding your OAuth client's client_id and client_secret as JSON"},
	}}
	if !reflect.DeepEqual(config.APIOAuth, want) {
		t.Errorf("oauth = %#v", config.APIOAuth)
	}
	grant := config.GetEntryByName(oauthGrantField)
	if grant == nil || !strings.Contains(grant.Description, `--auth-mode oauth --body <file>`) || strings.Contains(grant.Description, "--auth-mode streamkap_app") ||
		!strings.Contains(grant.Description, `With auth_mode = "streamkap_app", Connect opens a file picker`) {
		t.Errorf("the grant description must give the CLI command only for flows the CLI can finish: %#v", grant)
	}

	scoped := &ConnectorConfig{DisplayName: "Vendor", Config: []ConfigEntry{{Name: "auth_mode", UserDefined: true, Value: ValueObject{Control: "one-select"}}}}
	path = writeForm(t, `{"oauth_flows":[{"auth_mode":"delegated","host_field":"tenant_id","host_scope_field":"cloud","client_fields":["client_id","client_secret"]}],
		"json_schema":{"properties":{"auth_mode":{"type":"string","enum":["app_secret","delegated"],"default":"delegated"},"tenant_id":{"type":"string"},"cloud":{"type":"string"}}},"ui_schema":{}}`)
	if err := applyAPIFormContract(scoped, "vendor", path); err != nil {
		t.Fatal(err)
	}
	want = APIOAuth{AuthModeField: "auth_mode", HostField: "tenant_id", HostScopeField: "cloud", Flows: []APIOAuthFlow{
		{AuthModeValue: "delegated", ConnectCommand: "`streamkap sources start-source-oauth-connect vendor --environment <cloud>:<tenant_id> --body <file>`, the file holding your OAuth client's client_id and client_secret as JSON"},
	}}
	if !reflect.DeepEqual(scoped.APIOAuth, want) {
		t.Errorf("a host-scoped flow defaulted to = %#v", scoped.APIOAuth)
	}
	if !scoped.Config[0].IsRequired() || scoped.Config[0].HasDefault() {
		t.Error("an auth_mode defaulting to any Connect flow must be required with no default")
	}

	for name, form := range map[string]string{
		"mode without field": `{"oauth_flows":[{"auth_mode":"oauth"}],"json_schema":{"properties":{"key":{"type":"string"}}},"ui_schema":{}}`,
		"duplicate mode":     `{"oauth_flows":[{"auth_mode":"oauth"},{"auth_mode":"oauth"}],"json_schema":{"properties":{"auth_mode":{"type":"string","enum":["oauth"]}}},"ui_schema":{}}`,
		"hosts disagree":     `{"oauth_flows":[{"auth_mode":"a","host_field":"x"},{"auth_mode":"b"}],"json_schema":{"properties":{"auth_mode":{"type":"string","enum":["a","b"]},"x":{"type":"string"}}},"ui_schema":{}}`,
		"undeclared host":    `{"oauth_flows":[{"auth_mode":"a","host_field":"tenant","host_scope_field":"cloud"}],"json_schema":{"properties":{"auth_mode":{"type":"string","enum":["a"]},"tenant":{"type":"string"}}},"ui_schema":{}}`,
	} {
		if err := applyAPIFormContract(&ConnectorConfig{}, "vendor", writeForm(t, form)); err == nil {
			t.Errorf("%s: an OAuth flow the provider cannot express must stop generation", name)
		}
	}
}

// The backend's own JSON schema states what each mode or selection requires as
// if/then/else rules on one field; they reach the plan-time check unchanged.
func TestApplyAPIFormContractConditionalRequirements(t *testing.T) {
	entries := func() *ConnectorConfig {
		return &ConnectorConfig{Config: []ConfigEntry{
			{Name: "auth_mode", UserDefined: true, Value: ValueObject{Control: "one-select"}},
			{Name: "token", UserDefined: true, Value: ValueObject{Control: "password"}},
			{Name: "client_id", UserDefined: true, Value: ValueObject{Control: "string"}},
			{Name: "resources", UserDefined: true, Value: ValueObject{Control: "multi-select"}},
			{Name: "segment", UserDefined: true, Value: ValueObject{Control: "number"}},
			{Name: "region", UserDefined: true, Value: ValueObject{Control: "string"}},
		}}
	}
	properties := `"auth_mode":{"type":"string","enum":["token","client"],"default":"token"},"token":{"type":"string"},"client_id":{"type":"string"},
		"resources":{"type":"array","items":{"type":"string"},"default":["profiles"]},"segment":{"type":"integer"},"region":{"type":"string"},"system":{"type":"string"}`
	config := entries()
	path := writeForm(t, `{"json_schema":{"properties":{`+properties+`},"allOf":[
		{"if":{"properties":{"auth_mode":{"const":"client"}}},"then":{"properties":{"client_id":{"minLength":1}},"required":["client_id"]},"else":{"required":["token"]}},
		{"if":{"properties":{"resources":{"contains":{"const":"profiles"}}},"required":["resources"]},"then":{"properties":{"segment":{"type":"integer","minimum":1,"maximum":9}},"required":["segment"]}},
		{"if":{"properties":{"region":{"enum":["eu","us"]}}},"then":{"required":["token"]}},
		{"if":{"properties":{"region":{"const":"eu"}},"required":["region"]},"then":{"required":["client_id"]}}]},"ui_schema":{}}`)
	if err := applyAPIFormContract(config, "vendor", path); err != nil {
		t.Fatal(err)
	}
	// Unset, a field takes its default; without one, it passes an if that does not require it.
	want := []APIRequirement{
		{Field: "client_id", ConditionField: "auth_mode", ConditionValues: []string{"client"}},
		{Field: "token", ConditionField: "auth_mode", ConditionValues: []string{"client"}, Otherwise: true},
		{Field: "segment", ConditionField: "resources", ConditionValues: []string{"profiles"}, UnsetHolds: true, HasMinimum: true, Minimum: 1, HasMaximum: true, Maximum: 9},
		{Field: "token", ConditionField: "region", ConditionValues: []string{"eu", "us"}, UnsetHolds: true},
		{Field: "client_id", ConditionField: "region", ConditionValues: []string{"eu"}},
	}
	if !reflect.DeepEqual(config.APIRequirements, want) {
		t.Errorf("requirements = %#v", config.APIRequirements)
	}
	for name, rule := range map[string]string{
		"two condition fields":    `{"if":{"properties":{"auth_mode":{"const":"client"},"token":{"const":"x"}}},"then":{"required":["client_id"]}}`,
		"unknown keyword":         `{"if":{"properties":{"auth_mode":{"pattern":"c"}}},"then":{"required":["client_id"]}}`,
		"branch keyword":          `{"if":{"properties":{"auth_mode":{"const":"client"}}},"then":{"anyOf":[{"required":["client_id"]}]}}`,
		"undeclared field":        `{"if":{"properties":{"auth_mode":{"const":"client"}}},"then":{"required":["missing"]}}`,
		"field not configurable":  `{"if":{"properties":{"auth_mode":{"const":"client"}}},"then":{"required":["system"]}}`,
		"if requires another":     `{"if":{"properties":{"auth_mode":{"const":"client"}},"required":["token"]},"then":{"required":["client_id"]}}`,
		"no branch":               `{"if":{"properties":{"auth_mode":{"const":"client"}}}}`,
		"branch constraint":       `{"if":{"properties":{"auth_mode":{"const":"client"}}},"then":{"properties":{"client_id":{"pattern":"^c"}},"required":["client_id"]}}`,
		"longer minLength":        `{"if":{"properties":{"auth_mode":{"const":"client"}}},"then":{"properties":{"client_id":{"minLength":5}},"required":["client_id"]}}`,
		"bound on a string":       `{"if":{"properties":{"auth_mode":{"const":"client"}}},"then":{"properties":{"client_id":{"minimum":1}},"required":["client_id"]}}`,
		"constraint not required": `{"if":{"properties":{"auth_mode":{"const":"client"}}},"then":{"properties":{"token":{"type":"string"}},"required":["client_id"]}}`,
	} {
		form := `{"json_schema":{"properties":{` + properties + `},"allOf":[` + rule + `]},"ui_schema":{}}`
		if err := applyAPIFormContract(entries(), "vendor", writeForm(t, form)); err == nil {
			t.Errorf("%s: a requirement rule the provider cannot express must stop generation", name)
		}
	}
}

func TestApplyAPIFormContractDependentRequired(t *testing.T) {
	config := &ConnectorConfig{Config: []ConfigEntry{
		{Name: "app_id", UserDefined: true, Value: ValueObject{Control: "string"}},
		{Name: "app_secret", UserDefined: true, Value: ValueObject{Control: "password"}},
	}}
	path := writeForm(t, `{"json_schema":{"properties":{"app_id":{"type":"string"},"app_secret":{"type":"string"}},"dependentRequired":{"app_secret":["app_id"],"app_id":["app_secret"]}},"ui_schema":{}}`)
	if err := applyAPIFormContract(config, "vendor", path); err != nil {
		t.Fatal(err)
	}
	want := []APIDependency{{Field: "app_id", Requires: []string{"app_secret"}}, {Field: "app_secret", Requires: []string{"app_id"}}}
	if !reflect.DeepEqual(config.APIDependencies, want) {
		t.Errorf("dependencies = %#v", config.APIDependencies)
	}
	bad := writeForm(t, `{"json_schema":{"properties":{"app_id":{"type":"string"}},"dependentRequired":{"app_id":["app_secret"]}},"ui_schema":{}}`)
	if err := applyAPIFormContract(&ConnectorConfig{}, "vendor", bad); err == nil {
		t.Error("a dependency on an undeclared property must stop generation")
	}
}
