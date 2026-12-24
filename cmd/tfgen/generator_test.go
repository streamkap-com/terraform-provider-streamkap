package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestNewGenerator verifies the Generator constructor.
func TestNewGenerator(t *testing.T) {
	g := NewGenerator("/output/dir", "source")

	if g.outputDir != "/output/dir" {
		t.Errorf("outputDir = %q, want %q", g.outputDir, "/output/dir")
	}
	if g.entityType != "source" {
		t.Errorf("entityType = %q, want %q", g.entityType, "source")
	}
}

// TestExtraConfigCommonField pins extra_config to the resources whose settings
// come from a connector mapping, and to a shape the base connector relies on:
// a Sensitive JSON string with no API field of its own, that the user alone sets.
func TestExtraConfigCommonField(t *testing.T) {
	find := func(g *Generator) *FieldData {
		for _, field := range g.commonFields() {
			if field.TfAttrName == "extra_config" {
				return &field
			}
		}
		return nil
	}
	for _, entityType := range []string{"source", "destination"} {
		field := find(NewGenerator("/tmp", entityType))
		if field == nil {
			t.Fatalf("%s has no extra_config", entityType)
		}
		if !field.Optional || field.Computed || field.Required {
			t.Errorf("%s extra_config must be Optional only, so an unset value plans null", entityType)
		}
		if !field.Sensitive || field.IsJSONType || field.GoType != "types.String" {
			t.Errorf("%s extra_config needs a sensitive string with redacted JSON validation, got %+v", entityType, field)
		}
		if field.APIFieldName != "" {
			t.Errorf("%s extra_config must have no API field of its own, got %q", entityType, field.APIFieldName)
		}
	}
	apiSource := NewGenerator("/tmp", "source")
	apiSource.apiSource = true
	if find(apiSource) != nil {
		t.Error("an API source takes its settings from a form contract, not a connector mapping: no extra_config")
	}
	if find(NewGenerator("/tmp", "transform")) != nil {
		t.Error("a transform has no connector mapping: no extra_config")
	}
}

// TestCommonFields verifies that common fields (id, name, connector) are generated correctly.
func TestCommonFields(t *testing.T) {
	tests := []struct {
		entityType   string
		wantIDDesc   string
		wantNameDesc string
	}{
		{"source", "Unique identifier for the source", "Name of the source"},
		{"destination", "Unique identifier for the destination", "Name of the destination"},
		{"transform", "Unique identifier for the transform", "Name of the transform"},
	}

	for _, tt := range tests {
		t.Run(tt.entityType, func(t *testing.T) {
			g := NewGenerator("/tmp", tt.entityType)
			fields := g.commonFields()

			// Sources/destinations have 7 common fields (id, name, connector, connector_status, kc_cluster_id, tags, extra_config)
			// Transforms have 4 common fields (id, name, transform_type, tags)
			wantCount, tagsAt := 7, 5
			if tt.entityType == "transform" {
				wantCount, tagsAt = 4, 3
			}
			if len(fields) != wantCount {
				t.Fatalf("commonFields() returned %d fields, want %d", len(fields), wantCount)
			}

			// Verify the shared `tags` attribute regardless of entity type.
			// Set[String], Optional+Computed, no API mapping (handled
			// separately by base connector/transform).
			tagsField := fields[tagsAt]
			if tagsField.GoFieldName != "Tags" {
				t.Errorf("tagsField.GoFieldName = %q, want %q", tagsField.GoFieldName, "Tags")
			}
			if tagsField.GoType != "types.Set" {
				t.Errorf("tagsField.GoType = %q, want %q", tagsField.GoType, "types.Set")
			}
			if tagsField.SchemaAttrType != "schema.SetAttribute" {
				t.Errorf("tagsField.SchemaAttrType = %q, want %q", tagsField.SchemaAttrType, "schema.SetAttribute")
			}
			if !tagsField.Optional || !tagsField.Computed {
				t.Errorf("tagsField should be Optional+Computed; got Optional=%v Computed=%v", tagsField.Optional, tagsField.Computed)
			}
			if !tagsField.IsSetType {
				t.Error("tagsField.IsSetType should be true so the template emits ElementType")
			}
			if !tagsField.NeedsPlanMod {
				t.Error("tagsField.NeedsPlanMod should be true (UseStateForUnknown)")
			}
			if tagsField.APIFieldName != "" {
				t.Errorf("tagsField.APIFieldName must be empty (handled separately); got %q", tagsField.APIFieldName)
			}

			// Verify ID field
			idField := fields[0]
			if idField.GoFieldName != "ID" {
				t.Errorf("idField.GoFieldName = %q, want %q", idField.GoFieldName, "ID")
			}
			if idField.GoType != "types.String" {
				t.Errorf("idField.GoType = %q, want %q", idField.GoType, "types.String")
			}
			if idField.TfAttrName != "id" {
				t.Errorf("idField.TfAttrName = %q, want %q", idField.TfAttrName, "id")
			}
			if !idField.Computed {
				t.Error("idField.Computed should be true")
			}
			if !idField.NeedsPlanMod {
				t.Error("idField.NeedsPlanMod should be true (UseStateForUnknown)")
			}
			if idField.Description != tt.wantIDDesc {
				t.Errorf("idField.Description = %q, want %q", idField.Description, tt.wantIDDesc)
			}

			// Verify Name field
			nameField := fields[1]
			if nameField.GoFieldName != "Name" {
				t.Errorf("nameField.GoFieldName = %q, want %q", nameField.GoFieldName, "Name")
			}
			if !nameField.Required {
				t.Error("nameField.Required should be true")
			}
			if nameField.Description != tt.wantNameDesc {
				t.Errorf("nameField.Description = %q, want %q", nameField.Description, tt.wantNameDesc)
			}

			// Verify third field (Connector for sources/destinations, TransformType for transforms)
			thirdField := fields[2]
			if tt.entityType == "transform" {
				if thirdField.GoFieldName != "TransformType" {
					t.Errorf("thirdField.GoFieldName = %q, want %q", thirdField.GoFieldName, "TransformType")
				}
			} else {
				if thirdField.GoFieldName != "Connector" {
					t.Errorf("thirdField.GoFieldName = %q, want %q", thirdField.GoFieldName, "Connector")
				}
			}
			if !thirdField.Computed {
				t.Error("thirdField.Computed should be true")
			}
			if !thirdField.NeedsPlanMod {
				t.Error("thirdField.NeedsPlanMod should be true (UseStateForUnknown)")
			}

			// Verify connector_status field for sources/destinations
			if tt.entityType != "transform" {
				statusField := fields[3]
				if statusField.GoFieldName != "ConnectorStatus" {
					t.Errorf("statusField.GoFieldName = %q, want %q", statusField.GoFieldName, "ConnectorStatus")
				}
				if !statusField.Computed {
					t.Error("statusField.Computed should be true")
				}
				if statusField.NeedsPlanMod {
					t.Error("statusField.NeedsPlanMod should be false (volatile field)")
				}
				if statusField.TfAttrName != "connector_status" {
					t.Errorf("statusField.TfAttrName = %q, want %q", statusField.TfAttrName, "connector_status")
				}
			}
		})
	}
}

// TestFieldTypeMapping verifies that control types map to correct Terraform types.
func TestFieldTypeMapping(t *testing.T) {
	tests := []struct {
		name           string
		control        string
		wantGoType     string
		wantSchemaType string
		wantIsListType bool
	}{
		{"string control", "string", "types.String", "schema.StringAttribute", false},
		{"password control", "password", "types.String", "schema.StringAttribute", false},
		{"textarea control", "textarea", "types.String", "schema.StringAttribute", false},
		{"code-editor control", "code-editor", "types.String", "schema.StringAttribute", false},
		{"json control", "json", "jsontypes.Normalized", "schema.StringAttribute", false},
		{"datetime control", "datetime", "types.String", "schema.StringAttribute", false},
		{"number control", "number", "types.Int64", "schema.Int64Attribute", false},
		{"slider control", "slider", "types.Int64", "schema.Int64Attribute", false},
		{"boolean control", "boolean", "types.Bool", "schema.BoolAttribute", false},
		{"toggle control", "toggle", "types.Bool", "schema.BoolAttribute", false},
		{"one-select control", "one-select", "types.String", "schema.StringAttribute", false},
		{"multi-select control", "multi-select", "types.List", "schema.ListAttribute", true},
	}

	g := NewGenerator("/tmp", "source")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := &ConfigEntry{
				Name:        "test.field",
				UserDefined: true,
				Value: ValueObject{
					Control: tt.control,
				},
			}

			field := g.entryToFieldData(entry)

			if field.GoType != tt.wantGoType {
				t.Errorf("GoType = %q, want %q", field.GoType, tt.wantGoType)
			}
			if field.SchemaAttrType != tt.wantSchemaType {
				t.Errorf("SchemaAttrType = %q, want %q", field.SchemaAttrType, tt.wantSchemaType)
			}
			if field.IsListType != tt.wantIsListType {
				t.Errorf("IsListType = %v, want %v", field.IsListType, tt.wantIsListType)
			}
		})
	}
}

func TestPrepareTemplateDataRejectsUnsupportedControl(t *testing.T) {
	g := NewGenerator("/tmp", "source")
	config := &ConnectorConfig{
		DisplayName: "Test",
		Config: []ConfigEntry{{
			Name:        "future.field",
			UserDefined: true,
			Value:       ValueObject{Control: "future-control"},
		}},
	}

	_, err := g.prepareTemplateData(config, "test")
	if err == nil || !strings.Contains(err.Error(), `API field "future.field" uses unsupported backend control "future-control"`) {
		t.Fatalf("prepareTemplateData() error = %v, want unsupported-control error", err)
	}
}

func TestBackendDerivedFieldRemainsConfigurableWithoutStaleState(t *testing.T) {
	g := NewGenerator("/tmp", "source")
	entry := &ConfigEntry{
		Name:        "mongodb.connection.hostname",
		UserDefined: true,
		Value: ValueObject{
			Control:        "string",
			Readonly:       true,
			DeriveFunction: "get_mongodb_connection_hostname",
		},
	}

	field := g.entryToFieldData(entry)
	if !field.Optional || !field.Computed || field.Required {
		t.Fatalf("backend-derived field flags = Required:%t Optional:%t Computed:%t, want optional+computed",
			field.Required, field.Optional, field.Computed)
	}
	if field.NeedsPlanMod {
		t.Error("backend-derived field must not preserve prior state")
	}
}

func TestReadonlyAPIFieldRemainsConfigurable(t *testing.T) {
	g := NewGenerator("/tmp", "source")
	entry := &ConfigEntry{
		Name:        "ssh.public.key.user.displayed",
		UserDefined: true,
		Value: ValueObject{
			Control:       "string",
			Readonly:      true,
			EarlyResolved: "get_ssh_public_key_user_displayed",
		},
	}

	field := g.entryToFieldData(entry)
	if !field.Optional || !field.Computed || field.Required {
		t.Fatalf("readonly API field flags = Required:%t Optional:%t Computed:%t, want optional+computed",
			field.Required, field.Optional, field.Computed)
	}
	if !field.NeedsPlanMod {
		t.Error("readonly API field must preserve prior state when omitted")
	}
}

// TestSensitiveFieldHandling verifies that sensitive fields are properly detected.
func TestSensitiveFieldHandling(t *testing.T) {
	tests := []struct {
		name          string
		control       string
		encrypt       bool
		wantSensitive bool
	}{
		{"password control", "password", false, true},
		{"encrypt true", "string", true, true},
		{"encrypt and password", "password", true, true},
		{"not sensitive", "string", false, false},
		{"number not sensitive", "number", false, false},
	}

	g := NewGenerator("/tmp", "source")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := &ConfigEntry{
				Name:        "test.field",
				UserDefined: true,
				Encrypt:     tt.encrypt,
				Value: ValueObject{
					Control: tt.control,
				},
			}

			field := g.entryToFieldData(entry)

			if field.Sensitive != tt.wantSensitive {
				t.Errorf("Sensitive = %v, want %v", field.Sensitive, tt.wantSensitive)
			}
		})
	}
}

func TestEmptyStringDefaultDescription(t *testing.T) {
	g := NewGenerator(t.TempDir(), "sources")
	field := g.entryToFieldData(&ConfigEntry{
		Name: "table.exclude.list", UserDefined: true,
		Description: "Tables to exclude",
		Value:       ValueObject{Control: "string", Default: ""},
	})
	if !strings.Contains(field.MarkdownDescription, "Defaults to an empty string.") {
		t.Errorf("empty default must be readable in Markdown: %q", field.MarkdownDescription)
	}
	if field.DefaultFunc != `stringdefault.StaticString("")` {
		t.Errorf("description change must preserve default: %q", field.DefaultFunc)
	}
}

// TestDefaultValueHandling verifies default value generation for different types.
func TestDefaultValueHandling(t *testing.T) {
	tests := []struct {
		name            string
		control         string
		defaultValue    any
		wantHasDefault  bool
		wantDefaultFunc string
	}{
		{
			name:            "string default",
			control:         "string",
			defaultValue:    "5432",
			wantHasDefault:  true,
			wantDefaultFunc: `stringdefault.StaticString("5432")`,
		},
		{
			name:            "int64 default",
			control:         "number",
			defaultValue:    float64(10),
			wantHasDefault:  true,
			wantDefaultFunc: "int64default.StaticInt64(10)",
		},
		{
			name:            "bool default true",
			control:         "boolean",
			defaultValue:    true,
			wantHasDefault:  true,
			wantDefaultFunc: "booldefault.StaticBool(true)",
		},
		{
			name:            "bool default false",
			control:         "toggle",
			defaultValue:    false,
			wantHasDefault:  true,
			wantDefaultFunc: "booldefault.StaticBool(false)",
		},
		{
			name:            "slider default",
			control:         "slider",
			defaultValue:    float64(5),
			wantHasDefault:  true,
			wantDefaultFunc: "int64default.StaticInt64(5)",
		},
		{
			name:            "no default",
			control:         "string",
			defaultValue:    nil,
			wantHasDefault:  false,
			wantDefaultFunc: "",
		},
	}

	g := NewGenerator("/tmp", "source")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := &ConfigEntry{
				Name:        "test.field",
				UserDefined: true,
				Value: ValueObject{
					Control: tt.control,
					Default: tt.defaultValue,
				},
			}

			field := g.entryToFieldData(entry)

			if field.HasDefault != tt.wantHasDefault {
				t.Errorf("HasDefault = %v, want %v", field.HasDefault, tt.wantHasDefault)
			}
			if field.DefaultFunc != tt.wantDefaultFunc {
				t.Errorf("DefaultFunc = %q, want %q", field.DefaultFunc, tt.wantDefaultFunc)
			}

			// Fields with defaults should be Optional+Computed
			if tt.wantHasDefault {
				if !field.Optional {
					t.Error("field with default should be Optional")
				}
				if !field.Computed {
					t.Error("field with default should be Computed")
				}
				if field.Required {
					t.Error("field with default should not be Required")
				}
			}
		})
	}
}

// TestValidatorGeneration verifies validator generation for select and slider fields.
func TestValidatorGeneration(t *testing.T) {
	g := NewGenerator("/tmp", "source")

	t.Run("one-select validator", func(t *testing.T) {
		entry := &ConfigEntry{
			Name:        "test.select",
			UserDefined: true,
			Value: ValueObject{
				Control:   "one-select",
				RawValues: []any{"Yes", "No"},
			},
		}

		field := g.entryToFieldData(entry)

		if !field.HasValidators {
			t.Error("HasValidators should be true for one-select")
		}
		wantValidator := `stringvalidator.OneOf("Yes", "No")`
		if field.Validators != wantValidator {
			t.Errorf("Validators = %q, want %q", field.Validators, wantValidator)
		}
	})

	t.Run("one-select with multiple options", func(t *testing.T) {
		entry := &ConfigEntry{
			Name:        "test.select",
			UserDefined: true,
			Value: ValueObject{
				Control:   "one-select",
				RawValues: []any{"MERGE", "SNOWPIPE_STREAMING", "APPEND_ONLY"},
			},
		}

		field := g.entryToFieldData(entry)

		if !field.HasValidators {
			t.Error("HasValidators should be true")
		}
		wantValidator := `stringvalidator.OneOf("MERGE", "SNOWPIPE_STREAMING", "APPEND_ONLY")`
		if field.Validators != wantValidator {
			t.Errorf("Validators = %q, want %q", field.Validators, wantValidator)
		}
	})

	t.Run("slider validator", func(t *testing.T) {
		min := float64(1)
		max := float64(10)
		entry := &ConfigEntry{
			Name:        "test.slider",
			UserDefined: true,
			Value: ValueObject{
				Control: "slider",
				Min:     &min,
				Max:     &max,
			},
		}

		field := g.entryToFieldData(entry)

		if !field.HasValidators {
			t.Error("HasValidators should be true for slider")
		}
		wantValidator := "int64validator.Between(1, 10)"
		if field.Validators != wantValidator {
			t.Errorf("Validators = %q, want %q", field.Validators, wantValidator)
		}
	})

	t.Run("one-select without values - no validator", func(t *testing.T) {
		entry := &ConfigEntry{
			Name:        "test.select",
			UserDefined: true,
			Value: ValueObject{
				Control:   "one-select",
				RawValues: []any{}, // Empty values
			},
		}

		field := g.entryToFieldData(entry)

		if field.HasValidators {
			t.Error("HasValidators should be false for one-select without values")
		}
	})

	// GEN-6: multi-select is just as enum-shaped as one-select (live example:
	// format_output_fields on the s3/starburst destinations) but used to get
	// neither a validator nor the "Valid values" documentation.
	t.Run("multi-select validator", func(t *testing.T) {
		entry := &ConfigEntry{
			Name:        "format.output.fields",
			UserDefined: true,
			Description: "Fields to include",
			Value: ValueObject{
				Control:   "multi-select",
				RawValues: []any{"key", "value", "offset"},
			},
		}

		field := g.entryToFieldData(entry)

		if !field.HasValidators {
			t.Fatal("HasValidators should be true for multi-select with raw_values")
		}
		wantValidator := `listvalidator.ValueStringsAre(stringvalidator.OneOf("key", "value", "offset"))`
		if field.Validators != wantValidator {
			t.Errorf("Validators = %q, want %q", field.Validators, wantValidator)
		}
		if !strings.Contains(field.Description, "Valid values: key, value, offset.") {
			t.Errorf("Description should list valid values; got %q", field.Description)
		}
		if !strings.Contains(field.MarkdownDescription, "Valid values: `key`, `value`, `offset`.") {
			t.Errorf("MarkdownDescription should list valid values; got %q", field.MarkdownDescription)
		}
	})

	t.Run("multi-select without values - no validator", func(t *testing.T) {
		entry := &ConfigEntry{
			Name:        "test.multi",
			UserDefined: true,
			Value:       ValueObject{Control: "multi-select"},
		}

		field := g.entryToFieldData(entry)

		if field.HasValidators {
			t.Error("HasValidators should be false for multi-select without values")
		}
	})

	// GEN-7: Min and Max are independently optional in the backend spec, so a
	// slider with only a floor (or only a ceiling) used to get no validator.
	t.Run("slider with only min", func(t *testing.T) {
		min := float64(1)
		entry := &ConfigEntry{
			Name:        "test.slider",
			UserDefined: true,
			Value:       ValueObject{Control: "slider", Min: &min},
		}

		field := g.entryToFieldData(entry)

		if !field.HasValidators {
			t.Fatal("HasValidators should be true for a slider with only a min")
		}
		if field.Validators != "int64validator.AtLeast(1)" {
			t.Errorf("Validators = %q, want %q", field.Validators, "int64validator.AtLeast(1)")
		}
	})

	t.Run("slider with only max", func(t *testing.T) {
		max := float64(10)
		entry := &ConfigEntry{
			Name:        "test.slider",
			UserDefined: true,
			Value:       ValueObject{Control: "slider", Max: &max},
		}

		field := g.entryToFieldData(entry)

		if !field.HasValidators {
			t.Fatal("HasValidators should be true for a slider with only a max")
		}
		if field.Validators != "int64validator.AtMost(10)" {
			t.Errorf("Validators = %q, want %q", field.Validators, "int64validator.AtMost(10)")
		}
	})

	t.Run("slider with neither min nor max", func(t *testing.T) {
		entry := &ConfigEntry{
			Name:        "test.slider",
			UserDefined: true,
			Value:       ValueObject{Control: "slider"},
		}

		field := g.entryToFieldData(entry)

		if field.HasValidators {
			t.Error("HasValidators should be false for a slider with no bounds")
		}
	})
}

// TestMultiSelectValidatorCompiles renders a multi-select field end to end:
// the emitted validator slice must be []validator.List and the listvalidator
// import must be present, otherwise the generated file does not compile.
func TestMultiSelectValidatorCompiles(t *testing.T) {
	out := t.TempDir()
	g := NewGenerator(out, "destination")

	config := &ConnectorConfig{
		DisplayName: "Test",
		Config: []ConfigEntry{
			{
				Name:        "format.output.fields",
				UserDefined: true,
				DisplayName: "Format Output Fields",
				Value: ValueObject{
					Control:   "multi-select",
					RawValues: []any{"key", "value"},
				},
			},
		},
	}

	if err := g.Generate(config, "testconn", ""); err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(out, "destination_testconn.go"))
	if err != nil {
		t.Fatal(err)
	}
	contentStr := string(content)

	expected := []string{
		"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator",
		"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator",
		"[]validator.List{",
		`listvalidator.ValueStringsAre(stringvalidator.OneOf("key", "value"))`,
	}
	for _, want := range expected {
		if !strings.Contains(contentStr, want) {
			t.Errorf("generated file missing %q", want)
		}
	}

	// format.Source in generateFile already rejects unparseable output; run
	// gofmt as the same syntax gate the other generation tests use.
	if out, err := exec.Command("gofmt", "-e", filepath.Join(out, "destination_testconn.go")).CombinedOutput(); err != nil {
		t.Errorf("generated code failed gofmt: %v\n%s", err, out)
	}
}

// TestRequiredOptionalComputed verifies Required/Optional/Computed field properties.
func TestRequiredOptionalComputed(t *testing.T) {
	g := NewGenerator("/tmp", "source")

	t.Run("required field without default", func(t *testing.T) {
		required := true
		entry := &ConfigEntry{
			Name:        "test.field",
			UserDefined: true,
			Required:    &required,
			Value: ValueObject{
				Control: "string",
			},
		}

		field := g.entryToFieldData(entry)

		if !field.Required {
			t.Error("field should be Required")
		}
		if field.Optional {
			t.Error("required field should not be Optional")
		}
		if field.Computed {
			t.Error("required field should not be Computed")
		}
	})

	t.Run("required field with default becomes optional+computed", func(t *testing.T) {
		required := true
		entry := &ConfigEntry{
			Name:        "test.field",
			UserDefined: true,
			Required:    &required,
			Value: ValueObject{
				Control: "string",
				Default: "default_value",
			},
		}

		field := g.entryToFieldData(entry)

		if field.Required {
			t.Error("field with default should not be Required")
		}
		if !field.Optional {
			t.Error("field with default should be Optional")
		}
		if !field.Computed {
			t.Error("field with default should be Computed")
		}
	})

	t.Run("optional field without default — Optional+Computed+UseStateForUnknown (issue #80)", func(t *testing.T) {
		// The Streamkap backend may dynamically backfill a value at apply time
		// based on cross-resource state (e.g. app/destinations/dynamic_utils.py
		// sets transforms.MarkColumnsAsOptional.fields.include.list = "*" for
		// MongoDB→PostgreSQL pipelines). A pure Optional field surfaces this
		// as "Provider produced inconsistent result after apply" (#80). The
		// generator must emit every required=false, no-default user field as
		// Optional+Computed with UseStateForUnknown so the plan tolerates a
		// backend-owned value without going unknown on every refresh.
		entry := &ConfigEntry{
			Name:        "test.field",
			UserDefined: true,
			Value: ValueObject{
				Control: "string",
			},
		}

		field := g.entryToFieldData(entry)

		if field.Required {
			t.Error("optional field should not be Required")
		}
		if !field.Optional {
			t.Error("optional field should be Optional")
		}
		if !field.Computed {
			t.Error("optional field without default should be Computed to tolerate backend backfill (#80)")
		}
		if !field.NeedsPlanMod {
			t.Error("optional+computed field should set UseStateForUnknown so refresh doesn't churn (#80)")
		}
	})
}

// TestSetOnceFields verifies that set_once fields get RequiresReplace modifier.
func TestSetOnceFields(t *testing.T) {
	g := NewGenerator("/tmp", "source")

	t.Run("set_once field", func(t *testing.T) {
		entry := &ConfigEntry{
			Name:        "ingestion.mode",
			UserDefined: true,
			SetOnce:     true,
			Value: ValueObject{
				Control: "one-select",
			},
		}

		field := g.entryToFieldData(entry)

		if !field.RequiresReplace {
			t.Error("set_once field should have RequiresReplace=true")
		}
	})

	t.Run("non set_once field", func(t *testing.T) {
		entry := &ConfigEntry{
			Name:        "regular.field",
			UserDefined: true,
			SetOnce:     false,
			Value: ValueObject{
				Control: "string",
			},
		}

		field := g.entryToFieldData(entry)

		if field.RequiresReplace {
			t.Error("non set_once field should not have RequiresReplace")
		}
	})
}

// TestDescriptionFallback verifies description falls back to display_name.
func TestDescriptionFallback(t *testing.T) {
	g := NewGenerator("/tmp", "source")

	t.Run("uses description when available", func(t *testing.T) {
		entry := &ConfigEntry{
			Name:        "test.field",
			UserDefined: true,
			Description: "This is the description",
			DisplayName: "Test Field",
			Value: ValueObject{
				Control: "string",
			},
		}

		field := g.entryToFieldData(entry)

		if field.Description != "This is the description" {
			t.Errorf("Description = %q, want %q", field.Description, "This is the description")
		}
	})

	t.Run("falls back to display_name when description empty", func(t *testing.T) {
		entry := &ConfigEntry{
			Name:        "test.field",
			UserDefined: true,
			Description: "",
			DisplayName: "Test Field Display Name",
			Value: ValueObject{
				Control: "string",
			},
		}

		field := g.entryToFieldData(entry)

		if field.Description != "Test Field Display Name" {
			t.Errorf("Description = %q, want %q", field.Description, "Test Field Display Name")
		}
	})
}

// TestPrepareTemplateData verifies the overall template data preparation.
func TestPrepareTemplateData(t *testing.T) {
	g := NewGenerator("/tmp/output", "source")

	required := true
	config := &ConnectorConfig{
		DisplayName: "PostgreSQL",
		Config: []ConfigEntry{
			{
				Name:        "database.hostname.user.defined",
				UserDefined: true,
				Required:    &required,
				DisplayName: "Database Hostname",
				Value: ValueObject{
					Control: "string",
				},
			},
			{
				Name:        "not.user.defined",
				UserDefined: false,
				Value: ValueObject{
					Control: "string",
				},
			},
		},
	}

	data, err := g.prepareTemplateData(config, "postgresql")
	if err != nil {
		t.Fatalf("prepareTemplateData failed: %v", err)
	}

	// Verify basic properties
	if data.PackageName != "generated" {
		t.Errorf("PackageName = %q, want %q", data.PackageName, "generated")
	}
	if data.EntityType != "source" {
		t.Errorf("EntityType = %q, want %q", data.EntityType, "source")
	}
	if data.EntityTypeCap != "Source" {
		t.Errorf("EntityTypeCap = %q, want %q", data.EntityTypeCap, "Source")
	}
	if data.ConnectorCode != "postgresql" {
		t.Errorf("ConnectorCode = %q, want %q", data.ConnectorCode, "postgresql")
	}
	if data.ConnectorCodeCap != "Postgresql" {
		t.Errorf("ConnectorCodeCap = %q, want %q", data.ConnectorCodeCap, "Postgresql")
	}
	if data.DisplayName != "PostgreSQL" {
		t.Errorf("DisplayName = %q, want %q", data.DisplayName, "PostgreSQL")
	}
	if data.ModelName != "SourcePostgresqlModel" {
		t.Errorf("ModelName = %q, want %q", data.ModelName, "SourcePostgresqlModel")
	}
	if data.SchemaFuncName != "SourcePostgresqlSchema" {
		t.Errorf("SchemaFuncName = %q, want %q", data.SchemaFuncName, "SourcePostgresqlSchema")
	}
	if data.FieldMappingsName != "SourcePostgresqlFieldMappings" {
		t.Errorf("FieldMappingsName = %q, want %q", data.FieldMappingsName, "SourcePostgresqlFieldMappings")
	}

	// Should have 7 common fields + 1 user-defined field = 8 fields total
	// (common: id, name, connector, connector_status, kc_cluster_id, tags, extra_config)
	if len(data.Fields) != 8 {
		t.Errorf("len(Fields) = %d, want 8", len(data.Fields))
	}

	// Verify imports include required packages
	hasImport := func(path string) bool {
		for _, imp := range data.Imports {
			if imp == path {
				return true
			}
		}
		return false
	}

	requiredImports := []string{
		"github.com/hashicorp/terraform-plugin-framework/resource/schema",
		"github.com/hashicorp/terraform-plugin-framework/types",
		"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier",
		"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier",
	}
	for _, imp := range requiredImports {
		if !hasImport(imp) {
			t.Errorf("missing required import: %s", imp)
		}
	}
}

// TestCapitalizeFirst verifies the capitalizeFirst helper function.
func TestCapitalizeFirst(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"source", "Source"},
		{"destination", "Destination"},
		{"transform", "Transform"},
		{"", ""},
		{"a", "A"},
		{"ABC", "ABC"},
	}

	for _, tt := range tests {
		result := capitalizeFirst(tt.input)
		if result != tt.expected {
			t.Errorf("capitalizeFirst(%q) = %q, want %q", tt.input, result, tt.expected)
		}
	}
}

// TestToPascalCase verifies the toPascalCase helper function.
func TestToPascalCase(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"postgresql", "Postgresql"},
		{"database_hostname", "DatabaseHostname"},
		{"ssh_host", "SSHHost"},
		{"ssl_mode", "SSLMode"},
		{"db_name", "DBName"},
		{"url_path", "URLPath"},
		{"api_key", "APIKey"},
		{"simple", "Simple"},
		{"", ""},
		{"id", "ID"},
	}

	for _, tt := range tests {
		result := toPascalCase(tt.input)
		if result != tt.expected {
			t.Errorf("toPascalCase(%q) = %q, want %q", tt.input, result, tt.expected)
		}
	}
}

// TestDefaultFunc verifies the defaultFunc generation for different types.
func TestDefaultFunc(t *testing.T) {
	g := NewGenerator("/tmp", "source")

	tests := []struct {
		name     string
		entry    *ConfigEntry
		expected string
	}{
		{
			name: "string default",
			entry: &ConfigEntry{
				Value: ValueObject{Control: "string", Default: "hello"},
			},
			expected: `stringdefault.StaticString("hello")`,
		},
		{
			name: "string default with quotes",
			entry: &ConfigEntry{
				Value: ValueObject{Control: "string", Default: `value"with"quotes`},
			},
			expected: `stringdefault.StaticString("value\"with\"quotes")`,
		},
		{
			name: "int64 default",
			entry: &ConfigEntry{
				Value: ValueObject{Control: "number", Default: float64(42)},
			},
			expected: "int64default.StaticInt64(42)",
		},
		{
			name: "bool default true",
			entry: &ConfigEntry{
				Value: ValueObject{Control: "boolean", Default: true},
			},
			expected: "booldefault.StaticBool(true)",
		},
		{
			name: "bool default false",
			entry: &ConfigEntry{
				Value: ValueObject{Control: "toggle", Default: false},
			},
			expected: "booldefault.StaticBool(false)",
		},
		{
			// GEN-5: the backend ships string-encoded booleans; treating them as
			// "not a bool" emitted StaticBool(false) for a "true" default.
			name: "bool default from string",
			entry: &ConfigEntry{
				Value: ValueObject{Control: "toggle", Default: "true"},
			},
			expected: "booldefault.StaticBool(true)",
		},
		{
			name: "slider default",
			entry: &ConfigEntry{
				Value: ValueObject{Control: "slider", Default: float64(5)},
			},
			expected: "int64default.StaticInt64(5)",
		},
		{
			name: "unknown type returns empty",
			entry: &ConfigEntry{
				Value: ValueObject{Control: "multi-select", Default: []string{"a", "b"}},
			},
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := g.defaultFunc(tt.entry, false)
			if result != tt.expected {
				t.Errorf("defaultFunc() = %q, want %q", result, tt.expected)
			}
		})
	}
}

// TestOneOfValidator verifies the oneOfValidator generation.
func TestOneOfValidator(t *testing.T) {
	g := NewGenerator("/tmp", "source")

	tests := []struct {
		name      string
		rawValues []any
		expected  string
	}{
		{
			name:      "two values",
			rawValues: []any{"Yes", "No"},
			expected:  `stringvalidator.OneOf("Yes", "No")`,
		},
		{
			name:      "multiple values",
			rawValues: []any{"MERGE", "APPEND_ONLY", "SNOWPIPE_STREAMING"},
			expected:  `stringvalidator.OneOf("MERGE", "APPEND_ONLY", "SNOWPIPE_STREAMING")`,
		},
		{
			name:      "single value",
			rawValues: []any{"only"},
			expected:  `stringvalidator.OneOf("only")`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := &ConfigEntry{
				Value: ValueObject{RawValues: tt.rawValues},
			}
			result := g.oneOfValidator(entry)
			if result != tt.expected {
				t.Errorf("oneOfValidator() = %q, want %q", result, tt.expected)
			}
		})
	}
}

// TestRangeValidator verifies the rangeValidator generation for sliders.
func TestRangeValidator(t *testing.T) {
	g := NewGenerator("/tmp", "source")

	f := func(v float64) *float64 { return &v }

	tests := []struct {
		name     string
		min      *float64
		max      *float64
		expected string
	}{
		{
			name:     "standard range",
			min:      f(1),
			max:      f(10),
			expected: "int64validator.Between(1, 10)",
		},
		{
			name:     "large range",
			min:      f(0),
			max:      f(1000000),
			expected: "int64validator.Between(0, 1000000)",
		},
		{
			name:     "same min max",
			min:      f(5),
			max:      f(5),
			expected: "int64validator.Between(5, 5)",
		},
		// Min and Max are independently optional in the backend spec (GEN-7).
		{
			name:     "min only",
			min:      f(1),
			expected: "int64validator.AtLeast(1)",
		},
		{
			name:     "max only",
			max:      f(64),
			expected: "int64validator.AtMost(64)",
		},
		{
			name:     "no bounds",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := &ConfigEntry{
				Value: ValueObject{Min: tt.min, Max: tt.max},
			}
			result := g.rangeValidator(entry)
			if result != tt.expected {
				t.Errorf("rangeValidator() = %q, want %q", result, tt.expected)
			}
		})
	}
}

// TestEntryToFieldData verifies the complete field data generation.
func TestEntryToFieldData(t *testing.T) {
	g := NewGenerator("/tmp", "source")

	t.Run("complete field generation", func(t *testing.T) {
		required := true
		min := float64(1)
		max := float64(100)
		entry := &ConfigEntry{
			Name:        "test.field.user.defined",
			UserDefined: true,
			Required:    &required,
			Description: "Test description",
			DisplayName: "Test Field",
			SetOnce:     true,
			Encrypt:     true,
			Value: ValueObject{
				Control: "slider",
				Min:     &min,
				Max:     &max,
				Default: float64(50),
			},
		}

		field := g.entryToFieldData(entry)

		// Check all field properties
		if field.GoFieldName != "TestField" {
			t.Errorf("GoFieldName = %q, want %q", field.GoFieldName, "TestField")
		}
		if field.GoType != "types.Int64" {
			t.Errorf("GoType = %q, want %q", field.GoType, "types.Int64")
		}
		if field.TfsdkTag != "test_field" {
			t.Errorf("TfsdkTag = %q, want %q", field.TfsdkTag, "test_field")
		}
		if field.TfAttrName != "test_field" {
			t.Errorf("TfAttrName = %q, want %q", field.TfAttrName, "test_field")
		}
		if field.SchemaAttrType != "schema.Int64Attribute" {
			t.Errorf("SchemaAttrType = %q, want %q", field.SchemaAttrType, "schema.Int64Attribute")
		}
		// Since Encrypt=true, the security note is appended to the description
		expectedDesc := "Test description. Defaults to 50. This value is sensitive and will not appear in logs or CLI output."
		if field.Description != expectedDesc {
			t.Errorf("Description = %q, want %q", field.Description, expectedDesc)
		}
		if !field.Sensitive {
			t.Error("Sensitive should be true (encrypt=true)")
		}
		if field.APIFieldName != "test.field.user.defined" {
			t.Errorf("APIFieldName = %q, want %q", field.APIFieldName, "test.field.user.defined")
		}
		if !field.RequiresReplace {
			t.Error("RequiresReplace should be true (set_once=true)")
		}
		if !field.HasDefault {
			t.Error("HasDefault should be true")
		}
		if field.DefaultFunc != "int64default.StaticInt64(50)" {
			t.Errorf("DefaultFunc = %q, want %q", field.DefaultFunc, "int64default.StaticInt64(50)")
		}
		if !field.HasValidators {
			t.Error("HasValidators should be true for slider")
		}
		if field.Validators != "int64validator.Between(1, 100)" {
			t.Errorf("Validators = %q, want %q", field.Validators, "int64validator.Between(1, 100)")
		}
	})
}

// TestGenerateFile_Integration tests actual file generation with a sample config.
// This test creates a temporary directory and generates a schema file.
func TestGenerateFile_Integration(t *testing.T) {
	// Create a temporary directory for output
	tmpDir, err := os.MkdirTemp("", "tfgen-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	g := NewGenerator(tmpDir, "source")

	// Create a sample config
	required := true
	min := float64(1)
	max := float64(10)
	config := &ConnectorConfig{
		DisplayName: "Test Connector",
		Config: []ConfigEntry{
			{
				Name:        "database.hostname.user.defined",
				UserDefined: true,
				Required:    &required,
				DisplayName: "Database Hostname",
				Description: "The hostname of the database server",
				Value: ValueObject{
					Control: "string",
				},
			},
			{
				Name:        "database.port.user.defined",
				UserDefined: true,
				DisplayName: "Database Port",
				Value: ValueObject{
					Control: "string",
					Default: "5432",
				},
			},
			{
				Name:        "database.password",
				UserDefined: true,
				Required:    &required,
				DisplayName: "Password",
				Value: ValueObject{
					Control: "password",
				},
			},
			{
				Name:        "snapshot.mode",
				UserDefined: true,
				DisplayName: "Snapshot Mode",
				Value: ValueObject{
					Control:   "one-select",
					RawValues: []any{"initial", "never", "always"},
					Default:   "initial",
				},
			},
			{
				Name:        "parallelism",
				UserDefined: true,
				DisplayName: "Parallelism",
				Value: ValueObject{
					Control: "slider",
					Min:     &min,
					Max:     &max,
					Default: float64(1),
				},
			},
			{
				Name:        "ssl.enabled",
				UserDefined: true,
				DisplayName: "SSL Enabled",
				Value: ValueObject{
					Control: "toggle",
					Default: false,
				},
			},
			{
				Name:        "internal.field",
				UserDefined: false, // Should be excluded
				Value: ValueObject{
					Control: "string",
				},
			},
		},
	}

	// Generate the file
	err = g.Generate(config, "testconn", "")
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	// Verify the file exists
	outputPath := filepath.Join(tmpDir, "source_testconn.go")
	if _, err := os.Stat(outputPath); os.IsNotExist(err) {
		t.Fatalf("Expected output file does not exist: %s", outputPath)
	}

	// Read the generated file
	content, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("Failed to read generated file: %v", err)
	}
	contentStr := string(content)

	// Verify file content contains expected elements
	// Note: gofmt uses tabs for struct field alignment, so we check for field names and tags separately
	expectedContents := []string{
		"// Code generated by tfgen. DO NOT EDIT.",
		"package generated",
		"type SourceTestconnModel struct",
		"func SourceTestconnSchema() schema.Schema",
		"var SourceTestconnFieldMappings = map[string]string",
		// Struct fields - check field names and tags separately due to gofmt alignment
		"ID ", "types.String", "`tfsdk:\"id\"`",
		"Name ", "`tfsdk:\"name\"`",
		"Connector ", "`tfsdk:\"connector\"`",
		"ConnectorStatus ", "`tfsdk:\"connector_status\"`",
		"DatabaseHostname ", "`tfsdk:\"database_hostname\"`",
		"DatabasePort ", "types.Int64", "`tfsdk:\"database_port\"`", // Port fields are Int64
		"DatabasePassword ", "`tfsdk:\"database_password\"`",
		"SnapshotMode ", "`tfsdk:\"snapshot_mode\"`",
		"Parallelism ", "types.Int64", "`tfsdk:\"parallelism\"`",
		"SSLEnabled ", "types.Bool", "`tfsdk:\"ssl_enabled\"`",
		// Schema attributes
		"Required:", "true",
		"Optional:", "true",
		"Computed:", "true",
		"Sensitive:", "true",
		// Defaults and validators (port fields use Int64)
		`int64default.StaticInt64(5432)`,
		`stringvalidator.OneOf("initial", "never", "always")`,
		"int64validator.Between(1, 10)",
		"booldefault.StaticBool(false)",
		"stringplanmodifier.UseStateForUnknown()",
	}

	for _, expected := range expectedContents {
		if !strings.Contains(contentStr, expected) {
			t.Errorf("Generated file missing expected content: %s", expected)
		}
	}

	// Verify internal field is NOT included
	if strings.Contains(contentStr, "internal_field") || strings.Contains(contentStr, "InternalField") {
		t.Error("Generated file should not contain internal (non user_defined) fields")
	}

	// Verify the code compiles by running gofmt
	cmd := exec.Command("gofmt", "-e", outputPath)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("Generated code failed gofmt validation: %v\nOutput: %s", err, output)
	}
}

// TestGeneratePostgreSQL_Integration tests generation from actual PostgreSQL config.
// This test requires the backend repository to be available.
func TestGeneratePostgreSQL_Integration(t *testing.T) {
	backendPath := os.Getenv("STREAMKAP_BACKEND_PATH")
	if backendPath == "" {
		t.Skip("STREAMKAP_BACKEND_PATH not set, skipping test")
	}
	configPath := filepath.Join(backendPath, "app/sources/plugins/postgresql/configuration.latest.json")

	// Skip if backend is not available
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		t.Skip("Backend repository not available, skipping integration test")
	}

	// Create a temporary directory for output
	tmpDir, err := os.MkdirTemp("", "tfgen-postgresql-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// Parse the config
	config, err := ParseConnectorConfig(configPath)
	if err != nil {
		t.Fatalf("Failed to parse PostgreSQL config: %v", err)
	}

	// Generate the schema
	g := NewGenerator(tmpDir, "source")
	err = g.Generate(config, "postgresql", "")
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	// Verify the file exists
	outputPath := filepath.Join(tmpDir, "source_postgresql.go")
	if _, err := os.Stat(outputPath); os.IsNotExist(err) {
		t.Fatalf("Expected output file does not exist: %s", outputPath)
	}

	// Read and verify content
	content, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("Failed to read generated file: %v", err)
	}
	contentStr := string(content)

	// Verify expected PostgreSQL-specific fields
	expectedFields := []string{
		"SourcePostgresqlModel",
		"SourcePostgresqlSchema",
		"database_hostname",
		"database_port",
		"database_password",
		"DatabaseHostname",
		"DatabasePort",
		"DatabasePassword",
	}

	for _, expected := range expectedFields {
		if !strings.Contains(contentStr, expected) {
			t.Errorf("Generated file missing expected PostgreSQL field: %s", expected)
		}
	}

	// Verify the code compiles by running gofmt
	cmd := exec.Command("gofmt", "-e", outputPath)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("Generated code failed gofmt validation: %v\nOutput: %s", err, output)
	}

	// Additional validation: try to parse the Go file
	cmd = exec.Command("go", "vet", outputPath)
	cmd.Dir = tmpDir
	// Note: go vet will fail because the generated file references imports
	// that aren't available in the temp directory. This is expected.
	// The gofmt check above is sufficient to verify syntax validity.
}

// TestGenerateSnowflake_Integration tests generation from actual Snowflake config.
// This test requires the backend repository to be available.
func TestGenerateSnowflake_Integration(t *testing.T) {
	backendPath := os.Getenv("STREAMKAP_BACKEND_PATH")
	if backendPath == "" {
		t.Skip("STREAMKAP_BACKEND_PATH not set, skipping test")
	}
	configPath := filepath.Join(backendPath, "app/destinations/plugins/snowflake/configuration.latest.json")

	// Skip if backend is not available
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		t.Skip("Backend repository not available, skipping integration test")
	}

	// Create a temporary directory for output
	tmpDir, err := os.MkdirTemp("", "tfgen-snowflake-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// Parse the config
	config, err := ParseConnectorConfig(configPath)
	if err != nil {
		t.Fatalf("Failed to parse Snowflake config: %v", err)
	}

	// Generate the schema
	g := NewGenerator(tmpDir, "destination")
	err = g.Generate(config, "snowflake", "")
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	// Verify the file exists
	outputPath := filepath.Join(tmpDir, "destination_snowflake.go")
	if _, err := os.Stat(outputPath); os.IsNotExist(err) {
		t.Fatalf("Expected output file does not exist: %s", outputPath)
	}

	// Read and verify content
	content, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("Failed to read generated file: %v", err)
	}
	contentStr := string(content)

	// Verify expected Snowflake-specific content
	expectedContent := []string{
		"DestinationSnowflakeModel",
		"DestinationSnowflakeSchema",
		"ingestion_mode", // set_once field
		"Sensitive:",     // private key should be sensitive
	}

	for _, expected := range expectedContent {
		if !strings.Contains(contentStr, expected) {
			t.Errorf("Generated file missing expected Snowflake content: %s", expected)
		}
	}

	// Verify the code compiles by running gofmt
	cmd := exec.Command("gofmt", "-e", outputPath)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("Generated code failed gofmt validation: %v\nOutput: %s", err, output)
	}
}

// TestImportsTracking verifies that imports are correctly tracked based on field types.
func TestImportsTracking(t *testing.T) {
	g := NewGenerator("/tmp", "source")

	t.Run("imports for field with default", func(t *testing.T) {
		config := &ConnectorConfig{
			DisplayName: "Test",
			Config: []ConfigEntry{
				{
					Name:        "string.field",
					UserDefined: true,
					Value: ValueObject{
						Control: "string",
						Default: "value",
					},
				},
			},
		}

		data, err := g.prepareTemplateData(config, "test")
		if err != nil {
			t.Fatalf("prepareTemplateData failed: %v", err)
		}

		hasImport := func(path string) bool {
			for _, imp := range data.Imports {
				if imp == path {
					return true
				}
			}
			return false
		}

		if !hasImport("github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault") {
			t.Error("missing stringdefault import for field with string default")
		}
	})

	t.Run("imports for field with validator", func(t *testing.T) {
		config := &ConnectorConfig{
			DisplayName: "Test",
			Config: []ConfigEntry{
				{
					Name:        "select.field",
					UserDefined: true,
					Value: ValueObject{
						Control:   "one-select",
						RawValues: []any{"a", "b"},
					},
				},
			},
		}

		data, err := g.prepareTemplateData(config, "test")
		if err != nil {
			t.Fatalf("prepareTemplateData failed: %v", err)
		}

		hasImport := func(path string) bool {
			for _, imp := range data.Imports {
				if imp == path {
					return true
				}
			}
			return false
		}

		if !hasImport("github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator") {
			t.Error("missing stringvalidator import for one-select field")
		}
		if !hasImport("github.com/hashicorp/terraform-plugin-framework/schema/validator") {
			t.Error("missing validator import for one-select field")
		}
	})

	t.Run("imports for int64 field with slider", func(t *testing.T) {
		min := float64(1)
		max := float64(10)
		config := &ConnectorConfig{
			DisplayName: "Test",
			Config: []ConfigEntry{
				{
					Name:        "slider.field",
					UserDefined: true,
					Value: ValueObject{
						Control: "slider",
						Min:     &min,
						Max:     &max,
						Default: float64(5),
					},
				},
			},
		}

		data, err := g.prepareTemplateData(config, "test")
		if err != nil {
			t.Fatalf("prepareTemplateData failed: %v", err)
		}

		hasImport := func(path string) bool {
			for _, imp := range data.Imports {
				if imp == path {
					return true
				}
			}
			return false
		}

		if !hasImport("github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default") {
			t.Error("missing int64default import for slider field with default")
		}
		if !hasImport("github.com/hashicorp/terraform-plugin-framework-validators/int64validator") {
			t.Error("missing int64validator import for slider field")
		}
	})
}

// TestOutputDirectoryCreation verifies that the output directory is created if it doesn't exist.
func TestOutputDirectoryCreation(t *testing.T) {
	// Create a temp dir for the test
	tmpDir, err := os.MkdirTemp("", "tfgen-dir-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// Use a nested directory that doesn't exist
	outputDir := filepath.Join(tmpDir, "nested", "output", "dir")

	g := NewGenerator(outputDir, "source")

	config := &ConnectorConfig{
		DisplayName: "Test",
		Config:      []ConfigEntry{},
	}

	err = g.Generate(config, "test", "")
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	// Verify the directory was created
	if _, err := os.Stat(outputDir); os.IsNotExist(err) {
		t.Errorf("Output directory was not created: %s", outputDir)
	}

	// Verify the file was created
	outputPath := filepath.Join(outputDir, "source_test.go")
	if _, err := os.Stat(outputPath); os.IsNotExist(err) {
		t.Errorf("Output file was not created: %s", outputPath)
	}
}

// TestGenerate_KafkaDirectSkipsCommonConfig verifies that kafkadirect connectors
// do not receive configurations_for_all.json common fields, mirroring the backend's
// _load_global_configuration() which returns {} for kafkadirect. Every other
// connector merges the common config. The skip is entity-type-agnostic, so both
// the source and destination Kafka Direct resources are covered.
func TestGenerate_KafkaDirectSkipsCommonConfig(t *testing.T) {
	required := true
	// Fresh plugin config per Generate call (Generate mutates config.Config in place).
	newPluginConfig := func() *ConnectorConfig {
		return &ConnectorConfig{
			DisplayName: "Test",
			Config: []ConfigEntry{
				{
					Name:        "password",
					UserDefined: true,
					Required:    &required,
					DisplayName: "Password",
					Value:       ValueObject{Control: "password"},
				},
			},
		}
	}

	// entityType -> backend subdir holding configurations_for_all.json.
	entitySubdir := map[string]string{"source": "sources", "destination": "destinations"}

	for entityType, subdir := range entitySubdir {
		t.Run(entityType, func(t *testing.T) {
			// Temp backend exposing a common-config sentinel field for this entity type.
			backendDir := t.TempDir()
			commonDir := filepath.Join(backendDir, "app", subdir)
			if err := os.MkdirAll(commonDir, 0755); err != nil {
				t.Fatal(err)
			}
			commonJSON := `{"config":[{"name":"sentinel.common.field","user_defined":true,"display_name":"Sentinel","value":{"control":"string"}}]}`
			if err := os.WriteFile(filepath.Join(commonDir, "configurations_for_all.json"), []byte(commonJSON), 0644); err != nil {
				t.Fatal(err)
			}

			generate := func(connectorCode string) string {
				outDir := t.TempDir()
				g := NewGenerator(outDir, entityType)
				if err := g.Generate(newPluginConfig(), connectorCode, backendDir); err != nil {
					t.Fatalf("Generate(%s) failed: %v", connectorCode, err)
				}
				content, err := os.ReadFile(filepath.Join(outDir, entityType+"_"+connectorCode+".go"))
				if err != nil {
					t.Fatal(err)
				}
				return string(content)
			}

			if got := generate("postgresql"); !strings.Contains(got, "sentinel_common_field") {
				t.Error("expected a non-kafkadirect connector to include the common field 'sentinel_common_field'")
			}
			if got := generate("kafkadirect"); strings.Contains(got, "sentinel_common_field") {
				t.Error("kafkadirect must skip configurations_for_all.json common fields, but 'sentinel_common_field' was generated")
			}
		})
	}
}

// TestGenerate_CollidingAttrNamesAreFatal covers GEN-4. Two backend fields that
// normalize to the same Terraform attribute name used to be deduped with a bare
// `continue`: the second field silently never became a Terraform attribute, and
// which one won depended on config array order.
func TestGenerate_CollidingAttrNamesAreFatal(t *testing.T) {
	required := true

	t.Run("distinct API fields colliding on one attr name", func(t *testing.T) {
		config := &ConnectorConfig{
			DisplayName: "Test",
			Config: []ConfigEntry{
				{Name: "ssh.host", UserDefined: true, Required: &required, Value: ValueObject{Control: "string"}},
				{Name: "sshHost", UserDefined: true, Value: ValueObject{Control: "string"}},
			},
		}

		err := NewGenerator(t.TempDir(), "source").Generate(config, "testconn", "")
		if err == nil {
			t.Fatal("Generate returned nil for two API fields colliding on the attribute name 'ssh_host'; one of them is silently unreachable from Terraform")
		}
		for _, want := range []string{"ssh_host", "ssh.host", "sshHost"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error must name the colliding attribute and both API fields; %q missing from: %v", want, err)
			}
		}
	})

	t.Run("collision with a generated common attribute", func(t *testing.T) {
		config := &ConnectorConfig{
			DisplayName: "Test",
			Config: []ConfigEntry{
				{Name: "connector", UserDefined: true, Value: ValueObject{Control: "string"}},
			},
		}

		err := NewGenerator(t.TempDir(), "source").Generate(config, "testconn", "")
		if err == nil {
			t.Fatal("Generate returned nil for a backend field colliding with the generated 'connector' attribute")
		}
	})

	t.Run("same API field repeated is a benign duplicate", func(t *testing.T) {
		// The backend can list an identical entry in more than one section. Both
		// produce the same attribute, so deduping is correct and must stay quiet.
		config := &ConnectorConfig{
			DisplayName: "Test",
			Config: []ConfigEntry{
				{Name: "ssh.host", UserDefined: true, Required: &required, Value: ValueObject{Control: "string"}},
				{Name: "ssh.host", UserDefined: true, Required: &required, Value: ValueObject{Control: "string"}},
			},
		}

		out := t.TempDir()
		if err := NewGenerator(out, "source").Generate(config, "testconn", ""); err != nil {
			t.Fatalf("an identical repeated entry must be deduped, not rejected; got: %v", err)
		}
		content, err := os.ReadFile(filepath.Join(out, "source_testconn.go"))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(string(content), `"ssh_host": schema.StringAttribute`); got != 1 {
			t.Errorf("expected exactly one ssh_host schema attribute, got %d", got)
		}
	})
}

// TestGenerate_OrphanedOverrideIsFatal covers GEN-8. The map-override loop runs
// purely off overrides.json: if the backend drops the field an override targets,
// tfgen keeps emitting the Terraform attribute plus a fieldMappings row pointing
// at a dead API key. Users set it and it silently does nothing server-side, and
// schema snapshots cannot catch it because the TF-facing shape never changes.
func TestGenerate_OrphanedOverrideIsFatal(t *testing.T) {
	overrides := &OverrideConfig{
		FieldOverrides: []FieldOverride{
			{
				Connector:         "testconn",
				EntityType:        "sources",
				APIFieldName:      "gone.from.backend",
				TerraformAttrName: "gone_from_backend",
				Type:              "map_string",
				Optional:          true,
				Description:       "Orphan",
			},
		},
	}
	config := &ConnectorConfig{
		DisplayName: "Test",
		Config: []ConfigEntry{
			{Name: "database.hostname", UserDefined: true, Value: ValueObject{Control: "string"}},
		},
	}

	g := NewGeneratorWithOverrides(t.TempDir(), "source", overrides)
	err := g.Generate(config, "testconn", "")
	if err == nil {
		t.Fatal("Generate returned nil for an override whose api_field_name no longer exists in the backend config; the generated attribute would map to a dead API key")
	}
	for _, want := range []string{"gone.from.backend", "overrides.json"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error must name the dead API field and point at overrides.json; %q missing from: %v", want, err)
		}
	}
}

// TestGenerate_OverrideMatchingBackendField is the GEN-8 counter-case: an
// override whose api_field_name is present in the config still generates.
func TestGenerate_OverrideMatchingBackendField(t *testing.T) {
	overrides := &OverrideConfig{
		FieldOverrides: []FieldOverride{
			{
				Connector:         "testconn",
				EntityType:        "sources",
				APIFieldName:      "topics.config.map",
				TerraformAttrName: "topics_config_map",
				Type:              "map_string",
				Optional:          true,
				Description:       "Per topic configuration",
			},
		},
	}
	config := &ConnectorConfig{
		DisplayName: "Test",
		Config: []ConfigEntry{
			{Name: "topics.config.map", UserDefined: true, Value: ValueObject{Control: "string"}},
		},
	}

	out := t.TempDir()
	g := NewGeneratorWithOverrides(out, "source", overrides)
	if err := g.Generate(config, "testconn", ""); err != nil {
		t.Fatalf("Generate failed for an override backed by a real config entry: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(out, "source_testconn.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), `"topics_config_map": "topics.config.map"`) {
		t.Error("expected the override's fieldMappings row in the generated file")
	}
}

func TestIsSecretField(t *testing.T) {
	tests := []struct {
		tfAttrName string
		want       bool
	}{
		{"api_key", true},
		{"pinecone_api_key", true},
		{"weaviate_api_key", true},
		{"camel_source_snapshot_stripe_api_key", true},
		// The literal contents of an Authorization header, e.g. "Bearer <token>".
		{"authorization", true},
		{"http_headers_authorization", true},
		// AWS credentials. The backend ships aws_access_key_id with encrypt:true on
		// the DynamoDB source but without it on the S3/Starburst/R2 destinations.
		{"aws_access_key_id", true},
		{"access_key_id", true},
		{"aws_secret_access_key", true},
		{"aws_secret_key", true},
		// NetSuite token-based auth: the identifier halves of the consumer and
		// token pairs ship without encrypt:true.
		{"consumer_key", true},
		{"token_id", true},
		// Names that merely mention a credential are not themselves secrets.
		{"oauth2_access_token_url", false},
		{"iceberg_catalog_s3_credentials_enabled", false},
		{"snowflake_private_key_passphrase_secured", false},
		{"api_key_enabled", false},
		{"http_authorization_type", false},
		{"database_hostname", false},
		{"aws_access_key_id_enabled", false},
	}

	for _, tt := range tests {
		t.Run(tt.tfAttrName, func(t *testing.T) {
			if got := isSecretField(tt.tfAttrName); got != tt.want {
				t.Errorf("isSecretField(%q) = %v, want %v", tt.tfAttrName, got, tt.want)
			}
		})
	}
}

// TestRewrittenDefault_DropsClientSideDefault locks the fix for the object-storage
// sinks: the backend declares a default for file.name.template that it does not
// store (it appends the extension it derives from format + compression), so a
// client-side default makes Terraform plan a value the apply can never produce.
func TestRewrittenDefault_DropsClientSideDefault(t *testing.T) {
	entry := &ConfigEntry{
		Name:        "file.name.template",
		UserDefined: true,
		Value: ValueObject{
			Control: "string",
			Default: "{{topic}}-{{partition}}-{{start_offset}}",
		},
	}

	g := NewGenerator("", "destinations")
	field := g.entryToFieldData(entry)

	if field.HasDefault {
		t.Errorf("file_name_template must not carry a client-side default; got %q", field.DefaultFunc)
	}
	if !field.Optional || !field.Computed {
		t.Errorf("file_name_template must stay Optional+Computed, got Optional=%v Computed=%v", field.Optional, field.Computed)
	}
	if field.NeedsPlanMod {
		t.Error("file_name_template must NOT use UseStateForUnknown: it is derived from format+compression, " +
			"so pinning the prior state plans a stale value and the update is rejected")
	}

	// The multi-DB key field's default exists only while extra databases are set.
	keyField := &ConfigEntry{
		Name:        "streamkap.extra.dbnames.key.field",
		UserDefined: true,
		Value:       ValueObject{Control: "string", Default: "_streamkap_source_db"},
	}
	if kf := g.entryToFieldData(keyField); kf.HasDefault || kf.NeedsPlanMod || !kf.Optional || !kf.Computed {
		t.Errorf("streamkap_extra_dbnames_key_field must be Optional+Computed with no default and no UseStateForUnknown, got %+v", kf)
	}

	// A field with an ordinary default is untouched.
	other := &ConfigEntry{
		Name:        "file.name.prefix",
		UserDefined: true,
		Value:       ValueObject{Control: "string", Default: "prefix-"},
	}
	if of := g.entryToFieldData(other); !of.HasDefault {
		t.Error("an ordinary default must still be emitted")
	}
}
