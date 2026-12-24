package source

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/streamkap-com/terraform-provider-streamkap/internal/api"
)

// extraConfigAPI stands in for the Streamkap API: it records the config a save
// sent and answers reads and the settings lookup from fixed values.
type extraConfigAPI struct {
	api.StreamkapAPI
	sent        map[string]any
	stored      map[string]any
	settings    map[string]api.ConnectorSetting
	settingsErr error
	getErr      error
	getDeadline time.Time // zero when the read carried none
}

func (f *extraConfigAPI) CreateSource(_ context.Context, source api.Source) (*api.Source, error) {
	f.sent = source.Config
	return &api.Source{ID: "source-1", Name: source.Name, Connector: source.Connector, Config: f.stored}, nil
}

func (f *extraConfigAPI) UpdateSource(_ context.Context, id string, source api.Source) (*api.Source, error) {
	f.sent = source.Config
	return &api.Source{ID: id, Name: source.Name, Connector: source.Connector, Config: f.stored}, nil
}

func (f *extraConfigAPI) GetSource(ctx context.Context, id string) (*api.Source, error) {
	f.getDeadline, _ = ctx.Deadline()
	if f.getErr != nil {
		return nil, f.getErr
	}
	return &api.Source{ID: id, Name: "sqlserver", Connector: "sqlserveraws", Config: f.stored}, nil
}

func (f *extraConfigAPI) ConnectorSettings(context.Context, string, string) (map[string]api.ConnectorSetting, error) {
	return f.settings, f.settingsErr
}

// sqlServerFixture is the real SQL Server source resource wired to the fake
// API, with a builder for plan and state values (everything unset is null).
type sqlServerFixture struct {
	resource resource.Resource
	schema   schema.Schema
	api      *extraConfigAPI
}

func newSQLServerFixture(t *testing.T) *sqlServerFixture {
	t.Helper()
	ctx := context.Background()
	f := &sqlServerFixture{resource: NewSQLServerResource(), api: &extraConfigAPI{}}
	var configured resource.ConfigureResponse
	f.resource.(resource.ResourceWithConfigure).Configure(ctx, resource.ConfigureRequest{ProviderData: api.StreamkapAPI(f.api)}, &configured)
	if configured.Diagnostics.HasError() {
		t.Fatalf("configure: %v", configured.Diagnostics)
	}
	var schemaResp resource.SchemaResponse
	f.resource.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	f.schema = schemaResp.Schema
	return f
}

func (f *sqlServerFixture) raw(set map[string]string) tftypes.Value {
	objType := f.schema.Type().TerraformType(context.Background()).(tftypes.Object)
	values := map[string]tftypes.Value{}
	for name, attrType := range objType.AttributeTypes {
		values[name] = tftypes.NewValue(attrType, nil)
	}
	for name, value := range set {
		values[name] = tftypes.NewValue(tftypes.String, value)
	}
	return tftypes.NewValue(objType, values)
}

func (f *sqlServerFixture) extraConfig(t *testing.T, state tfsdk.State) string {
	t.Helper()
	var value *string
	if diags := state.GetAttribute(context.Background(), path.Root("extra_config"), &value); diags.HasError() {
		t.Fatalf("read extra_config from state: %v", diags)
	}
	if value == nil {
		return ""
	}
	return *value
}

func TestExtraConfigIsSentBesideTheTypedSettingsWithItsJSONTypes(t *testing.T) {
	f := newSQLServerFixture(t)
	configured := `{"preserve.debezium.envelope":true,"poll.interval.ms":250,"offset":9007199254740993,"note":"kept"}`
	plan := f.raw(map[string]string{"name": "sqlserver", "database_hostname": "sql.example.com", "extra_config": configured})

	resp := resource.CreateResponse{State: tfsdk.State{Schema: f.schema, Raw: plan}}
	f.resource.Create(context.Background(), resource.CreateRequest{
		Config: tfsdk.Config{Schema: f.schema, Raw: plan},
		Plan:   tfsdk.Plan{Schema: f.schema, Raw: plan},
	}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("create: %v", resp.Diagnostics)
	}

	if got := f.api.sent["preserve.debezium.envelope"]; got != true {
		t.Errorf("a JSON boolean must reach the API as a boolean, got %#v", got)
	}
	// Past 2^53 a float64 rounds; the number must reach the API as written.
	for key, want := range map[string]string{"poll.interval.ms": "250", "offset": "9007199254740993"} {
		if got, _ := json.Marshal(f.api.sent[key]); string(got) != want {
			t.Errorf("the JSON number %s must reach the API as %s, got %s", key, want, got)
		}
	}
	if got := f.api.sent["database.hostname.user.defined"]; got != "sql.example.com" {
		t.Errorf("the typed setting must still be sent, got %#v", got)
	}
	if got := f.extraConfig(t, resp.State); got != configured {
		t.Errorf("state must hold extra_config as planned, got %s", got)
	}
}

// A value computed from another resource is unknown while planning, so the plan
// check cannot see its keys; the save is the first place they exist.
func TestExtraConfigKeyOwnedByAnAttributeIsRefusedAtSaveToo(t *testing.T) {
	f := newSQLServerFixture(t)
	plan := f.raw(map[string]string{
		"name": "sqlserver", "database_hostname": "sql.example.com",
		"extra_config": `{"database.hostname.user.defined":"other.example.com"}`,
	})

	resp := resource.CreateResponse{State: tfsdk.State{Schema: f.schema, Raw: plan}}
	f.resource.Create(context.Background(), resource.CreateRequest{
		Config: tfsdk.Config{Schema: f.schema, Raw: plan},
		Plan:   tfsdk.Plan{Schema: f.schema, Raw: plan},
	}, &resp)

	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), `"database_hostname" attribute`) {
		t.Fatalf("the save must be refused naming the attribute, got %v", resp.Diagnostics)
	}
	if f.api.sent != nil {
		t.Errorf("nothing may reach the API, but a save was sent: %v", f.api.sent)
	}
}

func TestExtraConfigKeyDroppedFromThePlanIsClearedOnUpdate(t *testing.T) {
	f := newSQLServerFixture(t)
	state := f.raw(map[string]string{"id": "source-1", "name": "sqlserver", "extra_config": `{"gone":"x","kept":"y"}`})
	plan := f.raw(map[string]string{"id": "source-1", "name": "sqlserver", "extra_config": `{"kept":"y"}`})

	resp := resource.UpdateResponse{State: tfsdk.State{Schema: f.schema, Raw: state}}
	f.resource.Update(context.Background(), resource.UpdateRequest{
		Config: tfsdk.Config{Schema: f.schema, Raw: plan},
		Plan:   tfsdk.Plan{Schema: f.schema, Raw: plan},
		State:  tfsdk.State{Schema: f.schema, Raw: state},
	}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}

	// The API keeps a key the request omits, so only an explicit null clears it.
	if value, sent := f.api.sent["gone"]; !sent || value != nil {
		t.Errorf("the dropped key must be sent as null, got sent=%v value=%#v", sent, value)
	}
	if got := f.api.sent["kept"]; got != "y" {
		t.Errorf("the kept key must be sent unchanged, got %#v", got)
	}
}

func TestReadRefreshesOnlyTheExtraKeysTheUserConfigured(t *testing.T) {
	f := newSQLServerFixture(t)
	f.api.stored = map[string]any{
		"changed":         "new",
		"same":            "y",
		"secret":          nil, // not echoed
		"blank":           "the default the API stores for an empty value",
		"count":           "250", // a number stored as its string
		"connector.class": "derived by the API, never the user's",
	}
	state := f.raw(map[string]string{
		"id": "source-1", "name": "sqlserver",
		"extra_config": `{"changed":"old","same":"y","secret":"s3cret","blank":"","count":250,"offset":9007199254740993}`,
	})

	resp := resource.ReadResponse{State: tfsdk.State{Schema: f.schema, Raw: state}}
	f.resource.Read(context.Background(), resource.ReadRequest{State: tfsdk.State{Schema: f.schema, Raw: state}}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("read: %v", resp.Diagnostics)
	}

	refreshed := f.extraConfig(t, resp.State)
	// Rewriting one key must not round a number in another.
	if !strings.Contains(refreshed, `"offset":9007199254740993`) {
		t.Errorf("a large number must survive the refresh as written, got %s", refreshed)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(refreshed), &got); err != nil {
		t.Fatalf("extra_config in state is not JSON: %v", err)
	}
	// A value the API stores in another form stays as configured, or every plan would show a change.
	want := map[string]any{
		"changed": "new", "same": "y", "secret": "s3cret", "blank": "", "count": float64(250),
		"offset": float64(9007199254740993),
	}
	if len(got) != len(want) {
		t.Fatalf("extra_config = %v, want exactly %v", got, want)
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("extra_config[%q] = %#v, want %#v", key, got[key], value)
		}
	}
}

// The API can return a number as its string. State must keep the number as
// configured, exact digits included, or every plan would show a change.
func TestReadKeepsANumberTheAPIReturnsAsItsExactString(t *testing.T) {
	for _, number := range []string{"9007199254740993", "0.12345678901234567890"} {
		t.Run(number, func(t *testing.T) {
			f := newSQLServerFixture(t)
			f.api.stored = map[string]any{"offset": number}
			configured := `{"offset":` + number + `}`
			state := f.raw(map[string]string{"id": "source-1", "name": "sqlserver", "extra_config": configured})

			resp := resource.ReadResponse{State: tfsdk.State{Schema: f.schema, Raw: state}}
			f.resource.Read(context.Background(), resource.ReadRequest{State: tfsdk.State{Schema: f.schema, Raw: state}}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("read: %v", resp.Diagnostics)
			}
			if got := f.extraConfig(t, resp.State); got != configured {
				t.Errorf("extra_config = %s, want it unchanged: %s", got, configured)
			}
		})
	}
}

func TestPlanChecksExtraConfigKeys(t *testing.T) {
	accepted := map[string]api.ConnectorSetting{"preserve.debezium.envelope": {UserDefined: true}, "connector.class": {}}
	cases := []struct {
		name        string
		extra       string
		settingsErr error
		wantError   string
		wantWarning string
	}{
		{name: "a key the service accepts", extra: `{"preserve.debezium.envelope":true}`},
		{name: "a key a typed attribute sets", extra: `{"database.hostname.user.defined":"h"}`, wantError: `"database_hostname" attribute`},
		{name: "a key the service does not accept", extra: `{"preserve.debezium.envelop":true}`, wantError: "not a setting your Streamkap service accepts"},
		{name: "a key Streamkap derives", extra: `{"connector.class":"x"}`, wantError: "cannot be set"},
		{name: "not an object", extra: `["a"]`, wantError: "must be a JSON object"},
		{name: "invalid sensitive JSON", extra: `{"note":"private-marker"}]`, wantError: "must be a JSON object"},
		{
			name: "settings unreadable leaves the check to the API", extra: `{"anything":1}`,
			settingsErr: errors.New("503"), wantWarning: "were not checked",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSQLServerFixture(t)
			f.api.settings, f.api.settingsErr = accepted, tc.settingsErr
			plan := f.raw(map[string]string{
				"name": "sqlserver", "database_user": "sa", "database_password": "pw", "extra_config": tc.extra,
			})

			resp := resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: f.schema, Raw: plan}}
			f.resource.(resource.ResourceWithModifyPlan).ModifyPlan(context.Background(), resource.ModifyPlanRequest{
				Config: tfsdk.Config{Schema: f.schema, Raw: plan},
				Plan:   tfsdk.Plan{Schema: f.schema, Raw: plan},
				State:  tfsdk.State{Schema: f.schema, Raw: tftypes.NewValue(plan.Type(), nil)},
			}, &resp)

			var errs, warnings []string
			for _, d := range resp.Diagnostics {
				if d.Severity().String() == "Error" {
					errs = append(errs, d.Detail())
				} else {
					warnings = append(warnings, d.Summary())
				}
			}
			if tc.wantError == "" && len(errs) > 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			if strings.Contains(strings.Join(errs, " "), "private-marker") {
				t.Fatal("invalid extra_config leaked its contents in the diagnostic")
			}
			if tc.wantError != "" && !strings.Contains(strings.Join(errs, "\n"), tc.wantError) {
				t.Errorf("errors %v do not mention %q", errs, tc.wantError)
			}
			if tc.wantWarning != "" && !strings.Contains(strings.Join(warnings, "\n"), tc.wantWarning) {
				t.Errorf("warnings %v do not mention %q", warnings, tc.wantWarning)
			}
		})
	}
}

// A set_once setting keeps the value the connector was created with, and the
// API clears a removed key by sending null, which resolves to the default. So a
// set_once key in extra_config that changes, appears or goes away after create
// must plan a replacement, as a typed set_once attribute does. A key state does
// not hold (after an import, or on a connector older than extra_config) is
// compared with the live connector instead: replacing one that already runs
// with the value would re-snapshot a live source for nothing.
func TestPlanReplacesTheSourceWhenASetOnceExtraConfigKeyChanges(t *testing.T) {
	accepted := map[string]api.ConnectorSetting{
		"preserve.debezium.envelope": {UserDefined: true, SetOnce: true},
		"snapshot.size":              {UserDefined: true, SetOnce: true},
		"poll.interval.ms":           {UserDefined: true},
		// Set by the database_hostname attribute.
		"database.hostname.user.defined": {UserDefined: true, SetOnce: true},
	}
	cases := []struct {
		name, prior, planned string
		imported             bool
		live                 map[string]any
		liveErr              error
		unknown, want        bool
		wantWarning          string
		noWarning            bool
	}{
		{name: "changed", prior: `{"preserve.debezium.envelope":true}`, planned: `{"preserve.debezium.envelope":false}`, want: true, wantWarning: "replaces the connector"},
		{name: "same number after import", imported: true, planned: `{"snapshot.size":5.0}`, live: map[string]any{"snapshot.size": float64(5)}},
		{name: "same number in a string", prior: `{"snapshot.size":"5.0"}`, planned: `{"snapshot.size":5}`},
		{name: "two distinct large integers", prior: `{"snapshot.size":9007199254740992}`, planned: `{"snapshot.size":9007199254740993}`, want: true},
		{name: "different strings", prior: `{"snapshot.size":"007"}`, planned: `{"snapshot.size":"7"}`, want: true},
		{
			name: "added after create", prior: `{"poll.interval.ms":250}`, planned: `{"poll.interval.ms":250,"preserve.debezium.envelope":true}`,
			live: map[string]any{"preserve.debezium.envelope": "false"}, want: true,
		},
		{
			name: "first declared after import, the connector already runs with it", imported: true,
			planned: `{"preserve.debezium.envelope":true}`, live: map[string]any{"preserve.debezium.envelope": "true"},
		},
		{
			name: "first declared after import, the connector runs with another value", imported: true,
			planned: `{"preserve.debezium.envelope":true}`, live: map[string]any{"preserve.debezium.envelope": false}, want: true,
		},
		{
			name: "first declared, the API does not return the live value", imported: true,
			planned: `{"preserve.debezium.envelope":true}`, wantWarning: `"preserve.debezium.envelope" can only be set when the connector is created, and the connector's current value could not be read (the API does not return it)`,
		},
		{
			name: "first declared, the connector read fails", imported: true, liveErr: errors.New("503 Service Unavailable"),
			planned: `{"preserve.debezium.envelope":true}`, wantWarning: `current value could not be read (503 Service Unavailable)`,
		},
		{name: "removed", prior: `{"preserve.debezium.envelope":true,"poll.interval.ms":250}`, planned: `{"poll.interval.ms":250}`, want: true},
		{name: "extra_config removed", prior: `{"preserve.debezium.envelope":true}`, want: true},
		{
			name: "null added, the connector has a value", imported: true, planned: `{"preserve.debezium.envelope":null}`,
			live: map[string]any{"preserve.debezium.envelope": "false"}, wantWarning: `"preserve.debezium.envelope" is null, and the connector has a value for it now`,
		},
		{name: "null added, the connector has no value", imported: true, planned: `{"preserve.debezium.envelope":null}`, noWarning: true},
		{
			name: "null added, the connector read fails", imported: true, liveErr: errors.New("503 Service Unavailable"),
			planned: `{"preserve.debezium.envelope":null}`, wantWarning: `current value could not be read (503 Service Unavailable)`,
		},
		{
			name: "null kept", prior: `{"preserve.debezium.envelope":null}`, planned: `{"preserve.debezium.envelope":null,"poll.interval.ms":250}`,
			live: map[string]any{"preserve.debezium.envelope": "false"}, noWarning: true,
		},
		{name: "null removed", prior: `{"preserve.debezium.envelope":null}`, planned: `{}`, live: map[string]any{"preserve.debezium.envelope": "false"}},
		{name: "changed to null", prior: `{"preserve.debezium.envelope":true}`, planned: `{"preserve.debezium.envelope":null}`, want: true, wantWarning: "replaces the connector"},
		{name: "moved to its own attribute", prior: `{"database.hostname.user.defined":"sql.example.com"}`},
		{name: "same large integer after import", imported: true, planned: `{"snapshot.size":9007199254740993}`, live: map[string]any{"snapshot.size": float64(9007199254740993)}},
		{name: "same list of numbers after import", imported: true, planned: `{"snapshot.size":[1,2]}`, live: map[string]any{"snapshot.size": []any{float64(1), float64(2)}}},
		{name: "unknown until apply", prior: `{"poll.interval.ms":250}`, unknown: true, want: true, wantWarning: `known only at apply, so the connector is replaced: the value may change "preserve.debezium.envelope"`},
		{name: "same value in the form the API stores", prior: `{"preserve.debezium.envelope":"true"}`, planned: `{"preserve.debezium.envelope":true}`},
		{name: "same boolean in another case", prior: `{"preserve.debezium.envelope":"True"}`, planned: `{"preserve.debezium.envelope":true}`},
		{name: "another key changed", prior: `{"preserve.debezium.envelope":true,"poll.interval.ms":250}`, planned: `{"preserve.debezium.envelope":true,"poll.interval.ms":500}`},
		{name: "on create", planned: `{"preserve.debezium.envelope":true}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSQLServerFixture(t)
			f.api.settings, f.api.stored, f.api.getErr = accepted, tc.live, tc.liveErr
			set := func(extra string) map[string]string {
				values := map[string]string{"name": "sqlserver", "database_user": "sa", "database_password": "pw"}
				if extra != "" {
					values["extra_config"] = extra
				}
				return values
			}
			plan := f.raw(set(tc.planned))
			if tc.unknown {
				plan = withUnknown(t, plan, "extra_config")
			}
			state := tftypes.NewValue(plan.Type(), nil)
			if tc.prior != "" || tc.imported {
				values := set(tc.prior)
				values["id"] = "source-1"
				state = f.raw(values)
			}

			resp := resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: f.schema, Raw: plan}}
			f.resource.(resource.ResourceWithModifyPlan).ModifyPlan(context.Background(), resource.ModifyPlanRequest{
				Config: tfsdk.Config{Schema: f.schema, Raw: plan},
				Plan:   tfsdk.Plan{Schema: f.schema, Raw: plan},
				State:  tfsdk.State{Schema: f.schema, Raw: state},
			}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("plan: %v", resp.Diagnostics)
			}

			replaces := resp.RequiresReplace.Contains(path.Root("extra_config"))
			if replaces != tc.want {
				t.Errorf("extra_config requires replace = %v, want %v", replaces, tc.want)
			}
			var warnings []string
			for _, d := range resp.Diagnostics.Warnings() {
				warnings = append(warnings, d.Detail())
			}
			if tc.wantWarning != "" && !strings.Contains(strings.Join(warnings, "\n"), tc.wantWarning) {
				t.Errorf("warnings %v do not mention %q", warnings, tc.wantWarning)
			}
			if tc.noWarning && len(warnings) > 0 {
				t.Errorf("unexpected warnings: %v", warnings)
			}
		})
	}
}

// Reading the live connector only refines the replacement check, so an API that
// never answers must not hang the plan, which sets no deadline of its own.
func TestPlanGivesUpOnALiveReadThatDoesNotAnswer(t *testing.T) {
	f := newSQLServerFixture(t)
	f.api.settings = map[string]api.ConnectorSetting{"preserve.debezium.envelope": {UserDefined: true, SetOnce: true}}
	f.api.getErr = context.DeadlineExceeded
	values := map[string]string{"id": "source-1", "name": "sqlserver", "database_user": "sa", "database_password": "pw"}
	state := f.raw(values)
	values["extra_config"] = `{"preserve.debezium.envelope":true}`
	plan := f.raw(values)

	resp := resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: f.schema, Raw: plan}}
	f.resource.(resource.ResourceWithModifyPlan).ModifyPlan(context.Background(), resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: f.schema, Raw: plan},
		Plan:   tfsdk.Plan{Schema: f.schema, Raw: plan},
		State:  tfsdk.State{Schema: f.schema, Raw: state},
	}, &resp)

	if f.api.getDeadline.IsZero() {
		t.Error("the live read must carry a deadline")
	}
	if resp.Diagnostics.HasError() || len(resp.RequiresReplace) > 0 || resp.Diagnostics.WarningsCount() != 1 ||
		!strings.Contains(resp.Diagnostics.Warnings()[0].Detail(), "could not be read (context deadline exceeded)") {
		t.Errorf("want an in-place update with a warning, got replace %v and %v", resp.RequiresReplace, resp.Diagnostics)
	}
}

func withUnknown(t *testing.T, object tftypes.Value, attribute string) tftypes.Value {
	t.Helper()
	values := map[string]tftypes.Value{}
	if err := object.As(&values); err != nil {
		t.Fatal(err)
	}
	values[attribute] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
	return tftypes.NewValue(object.Type(), values)
}

// A connector the service does not list leaves the keys unchecked; the plan
// says so instead of passing them silently.
func TestPlanWarnsWhenTheServiceDoesNotListTheConnector(t *testing.T) {
	f := newSQLServerFixture(t)
	plan := f.raw(map[string]string{
		"name": "sqlserver", "database_user": "sa", "database_password": "pw", "extra_config": `{"anything":1}`,
	})

	resp := resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: f.schema, Raw: plan}}
	f.resource.(resource.ResourceWithModifyPlan).ModifyPlan(context.Background(), resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: f.schema, Raw: plan},
		Plan:   tfsdk.Plan{Schema: f.schema, Raw: plan},
		State:  tfsdk.State{Schema: f.schema, Raw: tftypes.NewValue(plan.Type(), nil)},
	}, &resp)

	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 ||
		!strings.Contains(resp.Diagnostics.Warnings()[0].Summary(), "were not checked") ||
		!strings.Contains(resp.Diagnostics.Warnings()[0].Detail(), "replacement") {
		t.Errorf("want one warning about unchecked keys and missed replacement, got %v", resp.Diagnostics)
	}
}
