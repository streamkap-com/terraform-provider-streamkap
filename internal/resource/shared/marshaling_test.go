package shared

import (
	"context"
	"reflect"
	"sort"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// testModel is a simple model struct used for testing marshaling functions.
type testModel struct {
	ID      types.String  `tfsdk:"id"`
	Name    types.String  `tfsdk:"name"`
	Port    types.Int64   `tfsdk:"port"`
	Enabled types.Bool    `tfsdk:"enabled"`
	Rate    types.Float64 `tfsdk:"rate"`
	Tags    types.List    `tfsdk:"tags"`
}

func TestBuildTfsdkFieldIndex(t *testing.T) {
	model := &testModel{}

	v, index := BuildTfsdkFieldIndex(model)

	if v.Kind() != reflect.Struct {
		t.Errorf("Expected struct kind, got %s", v.Kind())
	}

	expectedFields := []string{"id", "name", "port", "enabled", "rate", "tags"}
	for _, field := range expectedFields {
		if _, ok := index[field]; !ok {
			t.Errorf("Expected field %q in index", field)
		}
	}

	if len(index) != len(expectedFields) {
		t.Errorf("Expected %d fields, got %d", len(expectedFields), len(index))
	}
}

func TestBuildTfsdkFieldIndex_NonPointer(t *testing.T) {
	model := testModel{}

	v, index := BuildTfsdkFieldIndex(model)

	if v.Kind() != reflect.Struct {
		t.Errorf("Expected struct kind, got %s", v.Kind())
	}
	if len(index) != 6 {
		t.Errorf("Expected 6 fields, got %d", len(index))
	}
}

// testModelWithDeprecated embeds testModel and adds a deprecated-alias
// field, mirroring the pattern used for connector deprecated field support.
// The `old_name` alias targets the same API field as `name` in tests that
// exercise `ModelToConfigMap` with overlapping mappings.
type testModelWithDeprecated struct {
	testModel
	OldName types.String `tfsdk:"old_name"`
}

func TestBuildTfsdkFieldIndex_EmbeddedStruct(t *testing.T) {
	model := &testModelWithDeprecated{}

	v, index := BuildTfsdkFieldIndex(model)

	if v.Kind() != reflect.Struct {
		t.Errorf("Expected struct kind, got %s", v.Kind())
	}

	// Should find both embedded fields and direct fields
	expectedFields := []string{"id", "name", "port", "enabled", "rate", "tags", "old_name"}
	for _, field := range expectedFields {
		if _, ok := index[field]; !ok {
			t.Errorf("Expected field %q in index", field)
		}
	}

	if len(index) != len(expectedFields) {
		t.Errorf("Expected %d fields, got %d", len(expectedFields), len(index))
	}

	// Verify we can access embedded fields via FieldByIndex
	namePath := index["name"]
	nameField := v.FieldByIndex(namePath)
	if !nameField.IsValid() {
		t.Error("Expected valid field for 'name'")
	}

	// Verify we can access the outer deprecated field
	oldNamePath := index["old_name"]
	oldNameField := v.FieldByIndex(oldNamePath)
	if !oldNameField.IsValid() {
		t.Error("Expected valid field for 'old_name'")
	}
}

func TestExtractTerraformValue(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name     string
		value    any
		expected any
	}{
		{"string value", types.StringValue("hello"), "hello"},
		{"string null", types.StringNull(), nil},
		{"string unknown", types.StringUnknown(), nil},
		{"int64 value", types.Int64Value(42), int64(42)},
		{"int64 null", types.Int64Null(), nil},
		{"bool true", types.BoolValue(true), true},
		{"bool false", types.BoolValue(false), false},
		{"bool null", types.BoolNull(), nil},
		{"float64 value", types.Float64Value(3.14), 3.14},
		{"float64 null", types.Float64Null(), nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fieldValue := reflect.ValueOf(tt.value)
			result := ExtractTerraformValue(ctx, fieldValue, nil)
			if result != tt.expected {
				t.Errorf("ExtractTerraformValue() = %v, want %v", result, tt.expected)
			}
		})
	}
}

func TestExtractTerraformValue_WithHook(t *testing.T) {
	ctx := context.Background()

	hook := func(_ context.Context, fieldValue reflect.Value) (any, bool) {
		if s, ok := fieldValue.Interface().(string); ok {
			return "hooked:" + s, true
		}
		return nil, false
	}

	// Hook should be called for unrecognized types
	fieldValue := reflect.ValueOf("raw-string")
	result := ExtractTerraformValue(ctx, fieldValue, hook)
	if result != "hooked:raw-string" {
		t.Errorf("Expected hook result, got %v", result)
	}
}

func TestSetTerraformValue(t *testing.T) {
	ctx := context.Background()
	cfg := map[string]any{
		"name":    "test",
		"port":    float64(5432),
		"enabled": true,
		"rate":    3.14,
	}

	t.Run("string", func(t *testing.T) {
		var val types.String
		fieldValue := reflect.ValueOf(&val).Elem()
		SetTerraformValue(ctx, cfg, "name", fieldValue, nil)
		if val.ValueString() != "test" {
			t.Errorf("Expected 'test', got %q", val.ValueString())
		}
	})

	t.Run("int64", func(t *testing.T) {
		var val types.Int64
		fieldValue := reflect.ValueOf(&val).Elem()
		SetTerraformValue(ctx, cfg, "port", fieldValue, nil)
		if val.ValueInt64() != 5432 {
			t.Errorf("Expected 5432, got %d", val.ValueInt64())
		}
	})

	t.Run("bool", func(t *testing.T) {
		var val types.Bool
		fieldValue := reflect.ValueOf(&val).Elem()
		SetTerraformValue(ctx, cfg, "enabled", fieldValue, nil)
		if val.ValueBool() != true {
			t.Errorf("Expected true, got %t", val.ValueBool())
		}
	})

	t.Run("float64", func(t *testing.T) {
		var val types.Float64
		fieldValue := reflect.ValueOf(&val).Elem()
		SetTerraformValue(ctx, cfg, "rate", fieldValue, nil)
		if val.ValueFloat64() != 3.14 {
			t.Errorf("Expected 3.14, got %f", val.ValueFloat64())
		}
	})

	t.Run("missing key returns null", func(t *testing.T) {
		var val types.String
		fieldValue := reflect.ValueOf(&val).Elem()
		SetTerraformValue(ctx, cfg, "nonexistent", fieldValue, nil)
		if !val.IsNull() {
			t.Errorf("Expected null, got %v", val)
		}
	})
}

func TestModelToConfigMap(t *testing.T) {
	ctx := context.Background()
	mappings := map[string]string{
		"name":    "config.name",
		"port":    "config.port",
		"enabled": "config.enabled",
	}

	model := &testModel{
		ID:      types.StringValue("123"),
		Name:    types.StringValue("test-source"),
		Port:    types.Int64Value(5432),
		Enabled: types.BoolValue(true),
		Rate:    types.Float64Null(),
		Tags:    types.ListNull(types.StringType),
	}

	configMap, err := ModelToConfigMap(ctx, model, mappings, nil)
	if err != nil {
		t.Fatalf("ModelToConfigMap() error: %v", err)
	}

	if configMap["config.name"] != "test-source" {
		t.Errorf("Expected name 'test-source', got %v", configMap["config.name"])
	}
	if configMap["config.port"] != int64(5432) {
		t.Errorf("Expected port 5432, got %v", configMap["config.port"])
	}
	if configMap["config.enabled"] != true {
		t.Errorf("Expected enabled true, got %v", configMap["config.enabled"])
	}
	// ID should NOT be in configMap because it's not in the mappings
	if _, ok := configMap["id"]; ok {
		t.Error("ID should not be in config map (not in mappings)")
	}
}

// TestModelToConfigMap_AliasedFields_NonNilWins asserts that when two tfsdk
// attributes map to the same API field (deprecated-alias pattern), a nil
// (unset) value from one attribute does NOT clobber a non-nil value from
// the other. Map iteration order in Go is randomized, so before this guard
// the outcome was non-deterministic and could silently drop a user-set
// value on Create/Update.
func TestModelToConfigMap_AliasedFields_NonNilWins(t *testing.T) {
	ctx := context.Background()

	// Two tfsdk keys → same API field, simulating the old/new alias pattern.
	mappings := map[string]string{
		"name":     "api.field",
		"old_name": "api.field",
	}

	// Run many iterations to beat map randomization.
	for i := 0; i < 500; i++ {
		model := &testModelWithDeprecated{
			testModel: testModel{Name: types.StringValue("user-value")},
			// OldName left as zero-value types.String → null
		}
		cfg, err := ModelToConfigMap(ctx, model, mappings, nil)
		if err != nil {
			t.Fatalf("ModelToConfigMap error: %v", err)
		}
		got, ok := cfg["api.field"]
		if !ok {
			t.Fatal("api.field was not set")
		}
		if got != "user-value" {
			t.Fatalf("iter %d: expected %q, got %v (nil-clobber regression)", i, "user-value", got)
		}
	}
}

func TestModelToConfigMap_MissingField(t *testing.T) {
	ctx := context.Background()
	mappings := map[string]string{
		"nonexistent_field": "config.ghost",
	}

	model := &testModel{Name: types.StringValue("test")}

	configMap, err := ModelToConfigMap(ctx, model, mappings, nil)
	if err != nil {
		t.Fatalf("ModelToConfigMap() error: %v", err)
	}

	// Missing field should be skipped, not cause error
	if _, ok := configMap["config.ghost"]; ok {
		t.Error("Missing field should be skipped")
	}
}

func TestConfigMapToModel(t *testing.T) {
	ctx := context.Background()
	mappings := map[string]string{
		"name":    "config.name",
		"port":    "config.port",
		"enabled": "config.enabled",
		"rate":    "config.rate",
	}

	cfg := map[string]any{
		"config.name":    "test-source",
		"config.port":    float64(5432),
		"config.enabled": true,
		"config.rate":    3.14,
	}

	model := &testModel{}
	ConfigMapToModel(ctx, cfg, model, mappings, nil)

	if model.Name.ValueString() != "test-source" {
		t.Errorf("Expected name 'test-source', got %q", model.Name.ValueString())
	}
	if model.Port.ValueInt64() != 5432 {
		t.Errorf("Expected port 5432, got %d", model.Port.ValueInt64())
	}
	if model.Enabled.ValueBool() != true {
		t.Errorf("Expected enabled true, got %t", model.Enabled.ValueBool())
	}
	if model.Rate.ValueFloat64() != 3.14 {
		t.Errorf("Expected rate 3.14, got %f", model.Rate.ValueFloat64())
	}
}

func TestGetStringField(t *testing.T) {
	model := &testModel{
		Name: types.StringValue("test-name"),
	}

	if got := GetStringField(model, "Name"); got != "test-name" {
		t.Errorf("GetStringField(Name) = %q, want 'test-name'", got)
	}

	if got := GetStringField(model, "Nonexistent"); got != "" {
		t.Errorf("GetStringField(Nonexistent) = %q, want ''", got)
	}
}

func TestSetStringField(t *testing.T) {
	model := &testModel{}

	SetStringField(model, "Name", "new-name")
	if model.Name.ValueString() != "new-name" {
		t.Errorf("SetStringField(Name) = %q, want 'new-name'", model.Name.ValueString())
	}

	// Setting nonexistent field should not panic
	SetStringField(model, "Nonexistent", "value")
}

func TestGetSetStringField_NonPointer(t *testing.T) {
	// GetStringField should work with non-pointer models
	model := testModel{Name: types.StringValue("test")}
	if got := GetStringField(model, "Name"); got != "test" {
		t.Errorf("GetStringField(non-pointer) = %q, want 'test'", got)
	}

	// SetStringField needs pointer to actually modify
	SetStringField(&model, "Name", "modified")
	if model.Name.ValueString() != "modified" {
		t.Errorf("SetStringField(pointer) = %q, want 'modified'", model.Name.ValueString())
	}
}

// secretModel mirrors a connector with one user-supplied secret string field.
type secretModel struct {
	Name   types.String `tfsdk:"name"`
	Secret types.String `tfsdk:"secret"`
}

// TestPreserveKnownFields reproduces the write-only-secret round-trip:
// the user supplies a sensitive value in the plan, the backend echo nulls it
// (the Streamkap API returns null for a secret whose stored value is absent or
// decrypts to "null"), and the captured plan value must be restored so the
// applied state matches the plan. Without restoration Terraform aborts with
// "Provider produced inconsistent result after apply: <field>: inconsistent
// values for sensitive attribute".
func TestPreserveKnownFields(t *testing.T) {
	ctx := context.Background()
	mappings := map[string]string{
		"name":   "name",
		"secret": "secret.api.field",
	}

	t.Run("restores known plan secret when echo is null", func(t *testing.T) {
		model := &secretModel{Name: types.StringValue("dest"), Secret: types.StringValue("p@ss")}
		captured := CaptureFields(model, []string{"secret"})

		// Echo omits the secret -> ConfigMapToModel nulls it.
		ConfigMapToModel(ctx, map[string]any{"name": "dest"}, model, mappings, nil)
		if !model.Secret.IsNull() {
			t.Fatalf("precondition: expected echo to null the secret, got %#v", model.Secret)
		}

		PreserveKnownFields(model, captured)
		if model.Secret.ValueString() != "p@ss" {
			t.Errorf("secret not restored: got %q, want %q", model.Secret.ValueString(), "p@ss")
		}
	})

	t.Run("keeps echo value when plan secret was unknown", func(t *testing.T) {
		model := &secretModel{Name: types.StringValue("dest"), Secret: types.StringUnknown()}
		captured := CaptureFields(model, []string{"secret"})

		ConfigMapToModel(ctx, map[string]any{"name": "dest", "secret.api.field": "backend-value"}, model, mappings, nil)
		PreserveKnownFields(model, captured)
		if model.Secret.ValueString() != "backend-value" {
			t.Errorf("unknown plan should defer to echo: got %q, want %q", model.Secret.ValueString(), "backend-value")
		}
	})

	t.Run("keeps echo value when plan secret was null", func(t *testing.T) {
		model := &secretModel{Name: types.StringValue("dest"), Secret: types.StringNull()}
		captured := CaptureFields(model, []string{"secret"})

		ConfigMapToModel(ctx, map[string]any{"name": "dest", "secret.api.field": "backend-value"}, model, mappings, nil)
		PreserveKnownFields(model, captured)
		if model.Secret.ValueString() != "backend-value" {
			t.Errorf("null plan should defer to echo: got %q, want %q", model.Secret.ValueString(), "backend-value")
		}
	})

	t.Run("capture tolerates missing fields", func(t *testing.T) {
		model := &secretModel{Name: types.StringValue("dest"), Secret: types.StringValue("p@ss")}
		captured := CaptureFields(model, []string{"secret", "does_not_exist"})
		if len(captured) != 1 {
			t.Fatalf("expected 1 captured field, got %d", len(captured))
		}
		// Restoring into a model with no matching field must not panic.
		PreserveKnownFields(&testModel{}, captured)
	})
}

// TestFillNullFields covers the refresh (Read) half of the null-echo
// quirk: prior state is authoritative only where the API returned nothing.
func TestFillNullFields(t *testing.T) {
	ctx := context.Background()
	mappings := map[string]string{
		"name":   "name",
		"secret": "secret.api.field",
	}

	t.Run("restores prior state secret when the API nulls it", func(t *testing.T) {
		model := &secretModel{Name: types.StringValue("dest"), Secret: types.StringValue("p@ss")}
		captured := CaptureFields(model, []string{"secret"})

		ConfigMapToModel(ctx, map[string]any{"name": "dest"}, model, mappings, nil)
		if !model.Secret.IsNull() {
			t.Fatalf("precondition: expected the API response to null the secret, got %#v", model.Secret)
		}

		FillNullFields(model, captured)
		if model.Secret.ValueString() != "p@ss" {
			t.Errorf("secret not restored: got %q, want %q", model.Secret.ValueString(), "p@ss")
		}
	})

	t.Run("keeps the API value when it differs from prior state", func(t *testing.T) {
		model := &secretModel{Name: types.StringValue("dest"), Secret: types.StringValue("p@ss")}
		captured := CaptureFields(model, []string{"secret"})

		ConfigMapToModel(ctx, map[string]any{"name": "dest", "secret.api.field": "rotated"}, model, mappings, nil)
		FillNullFields(model, captured)
		if model.Secret.ValueString() != "rotated" {
			t.Errorf("out-of-band drift must survive refresh: got %q, want %q", model.Secret.ValueString(), "rotated")
		}
	})

	t.Run("keeps the API value on import when prior state is empty", func(t *testing.T) {
		model := &secretModel{}
		captured := CaptureFields(model, []string{"secret"})

		ConfigMapToModel(ctx, map[string]any{"name": "dest", "secret.api.field": "from-api"}, model, mappings, nil)
		FillNullFields(model, captured)
		if model.Secret.ValueString() != "from-api" {
			t.Errorf("import must take the API value: got %q, want %q", model.Secret.ValueString(), "from-api")
		}
	})

	t.Run("tolerates missing fields", func(t *testing.T) {
		captured := map[string]attr.Value{"does_not_exist": types.StringValue("x")}
		FillNullFields(&secretModel{}, captured)
	})

	t.Run("refills a null bool and int64 echo from the captured value", func(t *testing.T) {
		model := &testModel{Enabled: types.BoolValue(false), Port: types.Int64Value(1521)}
		captured := CaptureFields(model, []string{"enabled", "port"})

		ConfigMapToModel(ctx, map[string]any{}, model, map[string]string{"enabled": "lob.enabled", "port": "port"}, nil)
		if !model.Enabled.IsNull() || !model.Port.IsNull() {
			t.Fatalf("precondition: expected the API response to null both fields, got %#v / %#v", model.Enabled, model.Port)
		}

		FillNullFields(model, captured)
		if model.Enabled.IsNull() || model.Enabled.ValueBool() {
			t.Errorf("bool default not refilled: got %#v, want false", model.Enabled)
		}
		if model.Port.ValueInt64() != 1521 {
			t.Errorf("int64 default not refilled: got %#v, want 1521", model.Port)
		}
	})

	t.Run("never writes a captured value into a field of another type", func(t *testing.T) {
		model := &testModel{Port: types.Int64Null()}
		FillNullFields(model, map[string]attr.Value{"port": types.StringValue("1521")})
		if !model.Port.IsNull() {
			t.Errorf("type-mismatched capture must be ignored: got %#v", model.Port)
		}
	})
}

type multiDBModel struct {
	ExtraDbnames types.String `tfsdk:"streamkap_extra_dbnames"`
	KeyField     types.String `tfsdk:"streamkap_extra_dbnames_key_field"`
	Other        types.String `tfsdk:"other"`
}

// TestDefaultedAttrNamesRefillsMultiDBOff reproduces turning a multi-DB
// PostgreSQL source off with streamkap_extra_dbnames = "": the backend drops
// both multi-DB fields and echoes null, which Terraform rejects unless the
// planned values are put back. Other Optional+Computed strings without a
// Default keep their null echo.
func TestDefaultedAttrNamesRefillsMultiDBOff(t *testing.T) {
	s := schema.Schema{Attributes: map[string]schema.Attribute{
		"streamkap_extra_dbnames":           schema.StringAttribute{Optional: true, Computed: true},
		"streamkap_extra_dbnames_key_field": schema.StringAttribute{Optional: true, Computed: true},
		"other":                             schema.StringAttribute{Optional: true, Computed: true},
	}}
	got := DefaultedAttrNames(s)
	sort.Strings(got)
	if want := []string{"streamkap_extra_dbnames", "streamkap_extra_dbnames_key_field"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultedAttrNames() = %v, want %v", got, want)
	}

	model := &multiDBModel{
		ExtraDbnames: types.StringValue(""),
		KeyField:     types.StringValue("_streamkap_source_db"),
		Other:        types.StringValue("set"),
	}
	planned := CaptureFields(model, got)
	model.ExtraDbnames, model.KeyField, model.Other = types.StringNull(), types.StringNull(), types.StringNull()
	FillNullFields(model, planned)
	if model.ExtraDbnames.IsNull() || model.ExtraDbnames.ValueString() != "" {
		t.Errorf("streamkap_extra_dbnames not refilled: got %#v", model.ExtraDbnames)
	}
	if model.KeyField.ValueString() != "_streamkap_source_db" {
		t.Errorf("streamkap_extra_dbnames_key_field not refilled: got %#v", model.KeyField)
	}
	if !model.Other.IsNull() {
		t.Errorf("an ungated attribute without a Default must keep the null echo: got %#v", model.Other)
	}

	t.Run("multi-DB never enabled", func(t *testing.T) {
		never := &multiDBModel{ExtraDbnames: types.StringNull(), KeyField: types.StringNull(), Other: types.StringNull()}
		FillNullFields(never, CaptureFields(never, got))
		if !never.ExtraDbnames.IsNull() || !never.KeyField.IsNull() {
			t.Errorf("a source that never set multi-DB must keep both fields null: got %#v, %#v", never.ExtraDbnames, never.KeyField)
		}
	})
}
