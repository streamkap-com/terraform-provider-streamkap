// Package main provides the tfgen CLI tool for generating Terraform provider
// schemas from backend configuration files.
//
// # Generator Module (generator.go)
//
// This file implements the code generator that transforms parsed ConfigEntry
// data into Go source files containing Terraform schema definitions.
//
// # Output Format
//
// The generator produces Go files in internal/generated/ with:
//   - Model struct with tfsdk tags for state management
//   - Schema function returning schema.Schema with attributes
//   - FieldMappings map for API field name resolution
//
// # Configuration Files
//
// One JSON configuration file customizes the generation:
//
// overrides.json: Defines special handling for complex types that cannot be
// auto-generated, such as map_string and map_nested fields (e.g., Snowflake
// properties, ClickHouse custom_types).
//
// Deprecated v2 attribute aliases are NOT handled here. They are owned entirely
// by the hand-maintained wrapper files
// (internal/resource/{source,destination}/<connector>_generated.go), which
// declare the model field, schema attribute, and field mapping for each alias.
// See CLAUDE.md "Deprecated attribute pattern".
//
// # Key Components
//
// Generator: Orchestrates the code generation process, loading overrides, then
// iterating through connectors to generate schema files.
//
// TemplateData: Holds all data needed by the Go template, including package
// name, entity type, connector code, and processed field definitions.
//
// FieldData: Represents a single Terraform attribute with all schema properties
// (required, optional, computed, sensitive, default, validators).
//
// # Template Processing
//
// The schemaTemplate constant defines the Go template used for code generation.
// It produces properly formatted Go code with:
//   - "DO NOT EDIT" header comment
//   - Required imports
//   - Model struct with all fields
//   - Schema function with attribute definitions
//   - Field mappings for API translation
//
// # Sensitive Field Handling
//
// Fields marked with encrypt=true in backend config or using the password
// control generate Sensitive=true in the schema, preventing values from
// appearing in logs or CLI output. isSecretField force-marks credential-shaped
// names the backend ships unflagged.
//
// # Validator Generation
//
// The generator creates validators for:
//   - one-select enums (stringvalidator.OneOf from raw_values)
//   - multi-select enums (listvalidator.ValueStringsAre wrapping OneOf)
//   - Slider fields (int64validator Between/AtLeast/AtMost from min/max)
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"text/template"
	"unicode"
)

// Generator generates Terraform schema code from ConnectorConfig.
type Generator struct {
	outputDir  string
	entityType string // "source", "destination", "transform"
	overrides  *OverrideConfig
	apiSource  bool
}

// OverrideConfig holds all field overrides for map types and other special cases.
type OverrideConfig struct {
	FieldOverrides   []FieldOverride   `json:"field_overrides"`
	AdditionalFields []AdditionalField `json:"additional_fields"`
}

// AdditionalField represents an additional field to be added to a connector schema.
// This is used for fields that have user_defined=false in the backend config but
// should still be exposed in Terraform.
type AdditionalField struct {
	Connector         string   `json:"connector"`
	EntityType        string   `json:"entity_type"`
	APIFieldName      string   `json:"api_field_name"`
	TerraformAttrName string   `json:"terraform_attr_name"`
	Type              string   `json:"type"` // "string", "int64", "bool"
	Required          bool     `json:"required"`
	Optional          bool     `json:"optional"`
	Default           string   `json:"default,omitempty"`
	Description       string   `json:"description"`
	RawValues         []string `json:"raw_values,omitempty"` // For enum fields
}

// FieldOverride represents an override configuration for a specific field.
type FieldOverride struct {
	Connector         string                `json:"connector"`
	EntityType        string                `json:"entity_type"`
	APIFieldName      string                `json:"api_field_name"`
	TerraformAttrName string                `json:"terraform_attr_name"`
	Type              string                `json:"type"` // "map_string", "map_nested"
	Optional          bool                  `json:"optional"`
	Description       string                `json:"description"`
	NestedModelName   string                `json:"nested_model_name,omitempty"`
	NestedFields      []NestedFieldOverride `json:"nested_fields,omitempty"`
}

// NestedFieldOverride represents a field within a nested map model.
type NestedFieldOverride struct {
	Name              string            `json:"name"`
	TerraformAttrName string            `json:"terraform_attr_name"`
	Type              string            `json:"type"` // "string", "int64", "bool"
	Optional          bool              `json:"optional"`
	Required          bool              `json:"required"`
	Validators        []ValidatorConfig `json:"validators,omitempty"`
}

// ValidatorConfig represents a validator configuration.
type ValidatorConfig struct {
	Type  string `json:"type"`  // "int64_at_least", etc.
	Value int64  `json:"value"` // validator value
}

// LoadOverrides loads the override configuration from a JSON file.
func LoadOverrides(path string) (*OverrideConfig, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		if os.IsNotExist(err) {
			// Return empty config if file doesn't exist
			return &OverrideConfig{}, nil
		}
		return nil, fmt.Errorf("failed to read overrides file %s: %w", path, err)
	}

	var config OverrideConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse overrides file %s: %w", path, err)
	}

	return &config, nil
}

// NewGenerator creates a new Generator instance.
func NewGenerator(outputDir, entityType string) *Generator {
	return &Generator{
		outputDir:  outputDir,
		entityType: entityType,
	}
}

// NewGeneratorWithOverrides creates a new Generator instance with override configuration.
func NewGeneratorWithOverrides(outputDir, entityType string, overrides *OverrideConfig) *Generator {
	return &Generator{
		outputDir:  outputDir,
		entityType: entityType,
		overrides:  overrides,
	}
}

// getOverridesForConnector returns all field overrides for a specific connector.
func (g *Generator) getOverridesForConnector(connectorCode string) []FieldOverride {
	if g.overrides == nil {
		return nil
	}

	// Map entity type to match the JSON format (with 's' suffix)
	entityTypePlural := g.entityType + "s"

	var result []FieldOverride
	for _, override := range g.overrides.FieldOverrides {
		if override.Connector == connectorCode && override.EntityType == entityTypePlural {
			result = append(result, override)
		}
	}
	return result
}

// getAdditionalFieldsForConnector returns all additional field definitions for a specific connector.
func (g *Generator) getAdditionalFieldsForConnector(connectorCode string) []AdditionalField {
	if g.overrides == nil {
		return nil
	}

	// Map entity type to match the JSON format (with 's' suffix)
	entityTypePlural := g.entityType + "s"

	var result []AdditionalField
	for _, field := range g.overrides.AdditionalFields {
		if field.Connector == connectorCode && field.EntityType == entityTypePlural {
			result = append(result, field)
		}
	}
	return result
}

// loadCommonConfig loads the configurations_for_all.json file for a given entity type.
func (g *Generator) loadCommonConfig(backendPath string) (*ConnectorConfig, error) {
	var subdir string
	switch g.entityType {
	case "source":
		subdir = "sources"
	case "destination":
		subdir = "destinations"
	case "transform":
		subdir = "transforms"
	default:
		return nil, nil
	}
	commonPath := filepath.Join(backendPath, "app", subdir, "configurations_for_all.json")
	return ParseConnectorConfig(commonPath)
}

// Generate creates Terraform schema files from a ConnectorConfig.
// It merges common config fields from configurations_for_all.json for all entity types.
func (g *Generator) Generate(config *ConnectorConfig, connectorCode string, backendPath string) error {
	g.apiSource = config.APISource
	// Ensure output directory exists
	if err := os.MkdirAll(g.outputDir, 0750); err != nil {
		return fmt.Errorf("failed to create output directory %s: %w", g.outputDir, err)
	}

	// Merge common config fields from configurations_for_all.json.
	// kafkadirect is exempt: the backend's _load_global_configuration()
	// (app/utils/fetch_utils.py) returns {} for kafkadirect, so it resolves
	// against its plugin config alone. Merging the common fields here would
	// emit schema attributes the backend never accepts for kafkadirect.
	//
	// For every other connector the merge is mandatory: an unloadable common
	// config would silently strip the shared fields (consumer.override.*,
	// transforms.*, quote.identifiers, ...) from every schema in the run at once.
	if backendPath != "" && connectorCode != "kafkadirect" && !config.APISource {
		commonConfig, err := g.loadCommonConfig(backendPath)
		if err != nil {
			return fmt.Errorf("failed to load common %s config (configurations_for_all.json) required by %s: %w", g.entityType, connectorCode, err)
		}
		if commonConfig != nil {
			// Merge common config entries into the connector config
			// Only add entries that don't already exist (per-connector takes precedence)
			existingNames := make(map[string]bool)
			for _, entry := range config.Config {
				existingNames[entry.Name] = true
			}
			for _, entry := range commonConfig.Config {
				if !existingNames[entry.Name] {
					config.Config = append(config.Config, entry)
				}
			}
		}
	}

	// Prepare template data
	data, err := g.prepareTemplateData(config, connectorCode)
	if err != nil {
		return fmt.Errorf("failed to prepare %s %s schema: %w", g.entityType, connectorCode, err)
	}

	// Generate the file
	outputPath := filepath.Join(g.outputDir, fmt.Sprintf("%s_%s.go", g.entityType, connectorCode))
	if err := g.generateFile(outputPath, data); err != nil {
		return fmt.Errorf("failed to generate %s: %w", outputPath, err)
	}

	return nil
}

// TemplateData holds all data needed for template rendering.
type TemplateData struct {
	PackageName       string
	EntityType        string // "source", "destination", "transform"
	EntityTypeCap     string // "Source", "Destination", "Transform"
	ConnectorCode     string // e.g., "postgresql"
	ConnectorCodeCap  string // e.g., "Postgresql"
	DisplayName       string // e.g., "PostgreSQL"
	Article           string // "a" or "an" depending on DisplayName
	DocURL            string // connector-specific documentation URL
	APISource         bool
	APIConditions     []APICondition
	APIDependencies   []APIDependency
	APIRequirements   []APIRequirement
	APIOAuth          APIOAuth
	APIAuthModeField  string
	ModelName         string // e.g., "SourcePostgresqlModel"
	SchemaFuncName    string // e.g., "SourcePostgresqlSchema"
	FieldMappingsName string // e.g., "SourcePostgresqlFieldMappings"
	Fields            []FieldData
	MapFields         []MapFieldData    // Map type fields from overrides
	NestedModels      []NestedModelData // Nested model definitions for map fields
	Imports           []string
}

// MapFieldData holds data for map type fields.
type MapFieldData struct {
	GoFieldName         string // e.g., "AutoQADedupeTableMapping"
	GoType              string // e.g., "map[string]types.String" or "map[string]ModelName"
	TfsdkTag            string // e.g., "auto_qa_dedupe_table_mapping"
	TfAttrName          string // e.g., "auto_qa_dedupe_table_mapping"
	Description         string
	MarkdownDescription string
	Optional            bool
	IsNested            bool                  // true if MapNestedAttribute, false if MapAttribute
	NestedModelName     string                // Name of the nested model type (for nested maps)
	NestedAttributes    []NestedAttributeData // Attributes for nested model
	APIFieldName        string                // e.g., "auto.qa.dedupe.table.mapping"
}

// NestedAttributeData holds data for attributes within a nested map.
type NestedAttributeData struct {
	TfAttrName     string
	SchemaAttrType string // "schema.StringAttribute", "schema.Int64Attribute", etc.
	Optional       bool
	Required       bool
	HasValidators  bool
	Validators     string
}

// NestedModelData holds data for generating nested model type definitions.
type NestedModelData struct {
	ModelName string
	Fields    []NestedModelField
}

// NestedModelField holds data for a field within a nested model.
type NestedModelField struct {
	GoFieldName string
	GoType      string
	TfsdkTag    string
}

// FieldData holds data for a single field in the model and schema.
type FieldData struct {
	// Model fields
	GoFieldName string // e.g., "DatabaseHostname"
	GoType      string // e.g., "types.String"
	TfsdkTag    string // e.g., "database_hostname"

	// Schema fields
	TfAttrName          string // e.g., "database_hostname"
	SchemaAttrType      string // e.g., "schema.StringAttribute"
	Required            bool
	Optional            bool
	Computed            bool
	Sensitive           bool
	Description         string // Plain text description for CLI
	MarkdownDescription string // Rich markdown description for docs/AI
	HasDefault          bool
	DefaultFunc         string // e.g., "stringdefault.StaticString(\"5432\")"
	HasValidators       bool
	Validators          string // e.g., "stringvalidator.OneOf(\"Yes\", \"No\")"
	NeedsPlanMod        bool   // needs UseStateForUnknown plan modifier
	RequiresReplace     bool   // needs RequiresReplace plan modifier (set_once)
	IsListType          bool   // needs ElementType for ListAttribute
	IsSetType           bool   // needs ElementType for SetAttribute
	IsJSONType          bool   // needs CustomType for jsontypes.Normalized
	OwnBlock            bool   // struct field set apart by a blank line, so its wider type does not realign every other field

	// Field mapping
	APIFieldName string // e.g., "database.hostname.user.defined"
}

// commonAttrOwner labels the Terraform attributes tfgen synthesizes itself
// (id, name, connector, ...) in collision messages.
const commonAttrOwner = "a tfgen-generated common attribute"

// claimAttr records which source owns a Terraform attribute name and reports
// whether the caller should emit the field.
//
// Two *different* API fields that normalize to the same attribute name are
// unrepresentable: whichever loses is permanently unreachable from Terraform,
// and which one wins depends on config array order. Dropping it silently is how
// a backend field can vanish from the provider with no signal, so this is fatal.
//
// The *same* API field listed twice (the backend repeats entries across config
// sections) is a benign duplicate — both entries would produce an identical
// attribute, so dedupe quietly.
func claimAttr(owners map[string]string, tfAttrName, owner string) (bool, error) {
	prev, taken := owners[tfAttrName]
	if !taken {
		owners[tfAttrName] = owner
		return true, nil
	}
	if prev == owner {
		return false, nil
	}
	return false, fmt.Errorf(
		"terraform attribute %q is claimed by both %s and %s; one of them would be silently dropped and which one wins depends on config order — disambiguate the names upstream, or teach cmd/tfgen to rename one of them",
		tfAttrName, prev, owner)
}

// apiFieldOwner formats an API field name for collision messages.
func apiFieldOwner(apiFieldName string) string {
	return fmt.Sprintf("API field %q", apiFieldName)
}

// prepareTemplateData creates template data from the config.
func (g *Generator) prepareTemplateData(config *ConnectorConfig, connectorCode string) (*TemplateData, error) {
	entityTypeCap := capitalizeFirst(g.entityType)
	connectorCodeCap := toPascalCase(connectorCode)

	docURL := defaultDocURL
	if url, ok := connectorDocURLs[connectorCode]; ok {
		docURL = url
	}

	data := &TemplateData{
		PackageName:       "generated",
		EntityType:        g.entityType,
		EntityTypeCap:     entityTypeCap,
		ConnectorCode:     connectorCode,
		ConnectorCodeCap:  connectorCodeCap,
		DisplayName:       config.DisplayName,
		Article:           articleFor(config.DisplayName),
		DocURL:            docURL,
		APISource:         config.APISource,
		APIConditions:     config.APIConditions,
		APIDependencies:   config.APIDependencies,
		APIRequirements:   config.APIRequirements,
		APIOAuth:          config.APIOAuth,
		APIAuthModeField:  config.APIAuthModeField,
		ModelName:         entityTypeCap + connectorCodeCap + "Model",
		SchemaFuncName:    entityTypeCap + connectorCodeCap + "Schema",
		FieldMappingsName: entityTypeCap + connectorCodeCap + "FieldMappings",
		Fields:            []FieldData{},
	}

	// Track which imports we need
	imports := map[string]bool{
		"github.com/hashicorp/terraform-plugin-framework/resource/schema":            true,
		"github.com/hashicorp/terraform-plugin-framework/types":                      true,
		"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts": true,
	}

	// Add common fields first (id, name, connector/transform_type, kc_cluster_id)
	commonFields := g.commonFields()
	data.Fields = append(data.Fields, commonFields...)

	// Track imports required by common fields (e.g., kc_cluster_id has a string default)
	for _, cf := range commonFields {
		if cf.IsJSONType {
			imports["github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"] = true
		}
		if cf.HasDefault && cf.GoType == "types.String" {
			imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"] = true
		}
		if cf.NeedsPlanMod {
			imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"] = true
			switch cf.SchemaAttrType {
			case "schema.StringAttribute":
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"] = true
			case "schema.SetAttribute":
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"] = true
			}
		}
	}

	// Track which source owns each Terraform attribute name, so a collision can
	// be reported instead of silently dropping a field (see claimAttr).
	attrOwners := make(map[string]string)
	for _, f := range data.Fields {
		attrOwners[f.TfAttrName] = commonAttrOwner
	}

	// Collect every schema conflict in one pass so a single run reports all of
	// them rather than failing on the first.
	var problems []error

	// Get overrides for this connector to skip fields that have custom handling
	overrides := g.getOverridesForConnector(connectorCode)
	overrideAPIFields := make(map[string]bool)
	for _, override := range overrides {
		overrideAPIFields[override.APIFieldName] = true

		// An override is emitted purely from overrides.json, so if the backend
		// drops the field it targets, tfgen keeps shipping the Terraform
		// attribute and a fieldMappings row pointing at a dead API key: users
		// set it and it does nothing server-side. Schema snapshots can't catch
		// that — the TF-facing shape is unchanged.
		if config.GetEntryByName(override.APIFieldName) == nil {
			problems = append(problems, fmt.Errorf(
				"overrides.json: override %q (%s/%s) targets API field %q, which does not exist in this connector's backend config — remove the override, or restore the field upstream",
				override.TerraformAttrName, override.EntityType, override.Connector, override.APIFieldName))
		}
	}

	// Add user-defined fields from config
	for _, entry := range config.UserDefinedEntries() {
		// Skip transforms.name for transforms - it's handled by the common Name field
		if g.entityType == "transform" && entry.Name == "transforms.name" {
			continue
		}

		// Skip fields that have custom overrides (they'll be added separately)
		if overrideAPIFields[entry.Name] {
			continue
		}
		if !entry.HasSupportedControl() {
			problems = append(problems, fmt.Errorf(
				"API field %q uses unsupported backend control %q — teach cmd/tfgen how to map it before regenerating",
				entry.Name, entry.Value.Control))
			continue
		}

		field := g.entryToFieldData(&entry)

		emit, err := claimAttr(attrOwners, field.TfAttrName, apiFieldOwner(entry.Name))
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if !emit {
			continue
		}

		data.Fields = append(data.Fields, field)

		// Determine the effective type (port fields force Int64)
		effectiveType := entry.TerraformType()
		if isPortField(field.TfAttrName) {
			effectiveType = TerraformTypeInt64
		}

		// Track required imports based on field properties
		if effectiveType == TerraformTypeJSON {
			imports["github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"] = true
		}
		if field.HasDefault {
			switch effectiveType {
			case TerraformTypeString:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"] = true
			case TerraformTypeInt64:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"] = true
			case TerraformTypeBool:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"] = true
			}
		}
		if field.NeedsPlanMod || field.RequiresReplace {
			imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"] = true
		}
		if field.NeedsPlanMod {
			switch effectiveType {
			case TerraformTypeString:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"] = true
			case TerraformTypeInt64:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"] = true
			case TerraformTypeBool:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"] = true
			case TerraformTypeList:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"] = true
			case TerraformTypeJSON:
				// JSON type uses jsontypes.Normalized which doesn't need special plan modifiers
				// The value is normalized automatically
			}
		}
		if field.RequiresReplace {
			switch effectiveType {
			case TerraformTypeString:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"] = true
			case TerraformTypeInt64:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"] = true
			case TerraformTypeBool:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"] = true
			case TerraformTypeList:
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"] = true
			case TerraformTypeJSON:
				// JSON type doesn't typically require replace modifiers
			}
		}
		if field.HasValidators {
			switch effectiveType {
			case TerraformTypeString:
				imports["github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"] = true
				imports["github.com/hashicorp/terraform-plugin-framework/schema/validator"] = true
			case TerraformTypeInt64:
				imports["github.com/hashicorp/terraform-plugin-framework-validators/int64validator"] = true
				imports["github.com/hashicorp/terraform-plugin-framework/schema/validator"] = true
			case TerraformTypeList:
				imports["github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"] = true
				if strings.Contains(field.Validators, "stringvalidator.") {
					imports["github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"] = true
				}
				imports["github.com/hashicorp/terraform-plugin-framework/schema/validator"] = true
			}
		}
	}

	// Process map field overrides (overrides already loaded above)
	for _, override := range overrides {
		mapField := g.overrideToMapFieldData(&override)

		emit, err := claimAttr(attrOwners, mapField.TfAttrName, apiFieldOwner(override.APIFieldName))
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if !emit {
			continue
		}

		data.MapFields = append(data.MapFields, mapField)

		// Map overrides emit `Optional: true` only — NOT Computed.
		//
		// The model field for a `map_string` / `map_nested` override is a plain
		// Go map (`map[string]types.String` or `map[string]<NestedModel>`) that
		// physically cannot hold an unknown value. Marking the schema attribute
		// `Computed: true` forces the framework to plan an unknown on Create
		// (no prior state, no static default), which then crashes during plan
		// build with "Received unknown value, however the target type cannot
		// handle unknown values" (issue #82).
		//
		// The blanket Computed rule from issue #80 only made sense for scalar
		// `types.{String,Int64,Bool}` fields, which DO accept unknown.
		// The map overrides covered here (snowflake auto_qa_dedupe_table_mapping,
		// clickhouse topics_config_map) are all `user_defined: true` with no
		// backend dynamic backfill, so the
		// "planned null, got X" failure mode that motivated #80 doesn't apply.
		// If we ever migrate these to `types.Map`, Computed can come back.

		// Add nested model if this is a nested map
		if override.Type == "map_nested" && len(override.NestedFields) > 0 {
			nestedModel := g.overrideToNestedModelData(&override)
			data.NestedModels = append(data.NestedModels, nestedModel)

			// Add validator imports for nested fields
			for _, nf := range override.NestedFields {
				if len(nf.Validators) > 0 {
					switch nf.Type {
					case "int64":
						imports["github.com/hashicorp/terraform-plugin-framework-validators/int64validator"] = true
						imports["github.com/hashicorp/terraform-plugin-framework/schema/validator"] = true
					case "string":
						imports["github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"] = true
						imports["github.com/hashicorp/terraform-plugin-framework/schema/validator"] = true
					}
				}
			}
		}
	}

	// Process additional fields (fields with user_defined=false that should still be in Terraform)
	additionalFields := g.getAdditionalFieldsForConnector(connectorCode)
	for _, af := range additionalFields {
		// Same orphan hazard as field_overrides above: an additional_fields entry
		// is emitted straight from overrides.json, so a backend field that goes
		// away leaves a Terraform attribute mapped to a dead API key.
		if config.GetEntryByName(af.APIFieldName) == nil {
			problems = append(problems, fmt.Errorf(
				"overrides.json: additional field %q (%s/%s) targets API field %q, which does not exist in this connector's backend config — remove the entry, or restore the field upstream",
				af.TerraformAttrName, af.EntityType, af.Connector, af.APIFieldName))
			continue
		}

		field := g.additionalFieldToFieldData(&af)

		emit, err := claimAttr(attrOwners, field.TfAttrName, apiFieldOwner(af.APIFieldName))
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if !emit {
			continue
		}

		data.Fields = append(data.Fields, field)

		// Track required imports for additional fields
		if field.HasDefault {
			switch af.Type {
			case "string":
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"] = true
			case "int64":
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"] = true
			case "bool":
				imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"] = true
			}
		}
		if field.HasValidators {
			switch af.Type {
			case "string":
				imports["github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"] = true
				imports["github.com/hashicorp/terraform-plugin-framework/schema/validator"] = true
			case "int64":
				imports["github.com/hashicorp/terraform-plugin-framework-validators/int64validator"] = true
				imports["github.com/hashicorp/terraform-plugin-framework/schema/validator"] = true
			}
		}
	}

	// Add plan modifier imports for common fields (id, connector)
	imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"] = true
	imports["github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"] = true

	// Transforms need jsontypes for the implementation_json field added by base.go
	if g.entityType == "transform" {
		imports["github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"] = true
	}

	// Convert imports map to sorted slice
	data.Imports = make([]string, 0, len(imports))
	for imp := range imports {
		data.Imports = append(data.Imports, imp)
	}
	sort.Strings(data.Imports)

	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}

	return data, nil
}

// overrideToMapFieldData converts a FieldOverride to MapFieldData.
func (g *Generator) overrideToMapFieldData(override *FieldOverride) MapFieldData {
	goFieldName := toPascalCase(override.TerraformAttrName)

	field := MapFieldData{
		GoFieldName:         goFieldName,
		TfsdkTag:            override.TerraformAttrName,
		TfAttrName:          override.TerraformAttrName,
		Description:         override.Description,
		MarkdownDescription: override.Description,
		Optional:            override.Optional,
		APIFieldName:        override.APIFieldName,
	}

	switch override.Type {
	case "map_string":
		field.GoType = "map[string]types.String"
		field.IsNested = false
	case "map_nested":
		// Use lowercase first letter for nested model type to match main branch convention
		modelName := lowercaseFirst(override.NestedModelName)
		field.GoType = fmt.Sprintf("map[string]%s", modelName)
		field.IsNested = true
		field.NestedModelName = modelName

		// Convert nested fields to NestedAttributeData
		for _, nf := range override.NestedFields {
			attr := NestedAttributeData{
				TfAttrName: nf.TerraformAttrName,
				Optional:   nf.Optional,
				Required:   nf.Required,
			}

			// Determine schema attribute type
			switch nf.Type {
			case "string":
				attr.SchemaAttrType = "schema.StringAttribute"
			case "int64":
				attr.SchemaAttrType = "schema.Int64Attribute"
			case "bool":
				attr.SchemaAttrType = "schema.BoolAttribute"
			}

			// Add validators if present
			if len(nf.Validators) > 0 {
				attr.HasValidators = true
				var validators []string
				for _, v := range nf.Validators {
					switch v.Type {
					case "int64_at_least":
						validators = append(validators, fmt.Sprintf("int64validator.AtLeast(%d)", v.Value))
					}
				}
				attr.Validators = strings.Join(validators, ", ")
			}

			field.NestedAttributes = append(field.NestedAttributes, attr)
		}
	}

	return field
}

// overrideToNestedModelData converts a FieldOverride to NestedModelData.
func (g *Generator) overrideToNestedModelData(override *FieldOverride) NestedModelData {
	// Use lowercase first letter for model name to match main branch convention
	modelName := lowercaseFirst(override.NestedModelName)

	model := NestedModelData{
		ModelName: modelName,
	}

	for _, nf := range override.NestedFields {
		goFieldName := toPascalCase(nf.TerraformAttrName)
		var goType string
		switch nf.Type {
		case "string":
			goType = "types.String"
		case "int64":
			goType = "types.Int64"
		case "bool":
			goType = "types.Bool"
		}

		model.Fields = append(model.Fields, NestedModelField{
			GoFieldName: goFieldName,
			GoType:      goType,
			TfsdkTag:    nf.TerraformAttrName,
		})
	}

	return model
}

// additionalFieldToFieldData converts an AdditionalField to FieldData.
func (g *Generator) additionalFieldToFieldData(field *AdditionalField) FieldData {
	goFieldName := toPascalCase(field.TerraformAttrName)

	data := FieldData{
		GoFieldName:         goFieldName,
		TfsdkTag:            field.TerraformAttrName,
		TfAttrName:          field.TerraformAttrName,
		Description:         field.Description,
		MarkdownDescription: field.Description,
		APIFieldName:        field.APIFieldName,
	}

	// Determine Go type and schema attribute type
	switch field.Type {
	case "string":
		data.GoType = "types.String"
		data.SchemaAttrType = "schema.StringAttribute"
	case "int64":
		data.GoType = "types.Int64"
		data.SchemaAttrType = "schema.Int64Attribute"
	case "bool":
		data.GoType = "types.Bool"
		data.SchemaAttrType = "schema.BoolAttribute"
	default:
		data.GoType = "types.String"
		data.SchemaAttrType = "schema.StringAttribute"
	}

	// Determine Required/Optional/Computed
	if field.Required && field.Default == "" {
		data.Required = true
	} else if field.Default != "" {
		data.Optional = true
		data.Computed = true
		data.HasDefault = true

		// Generate default function
		data.Description = ensureTrailingPeriod(data.Description)
		data.MarkdownDescription = ensureTrailingPeriod(data.MarkdownDescription)
		switch field.Type {
		case "string":
			data.DefaultFunc = fmt.Sprintf("stringdefault.StaticString(%q)", field.Default)
			data.Description = data.Description + fmt.Sprintf(" Defaults to %q.", field.Default)
			data.MarkdownDescription = data.MarkdownDescription + fmt.Sprintf(" Defaults to `%s`.", field.Default)
		case "int64":
			data.DefaultFunc = fmt.Sprintf("int64default.StaticInt64(%s)", field.Default)
			data.Description = data.Description + fmt.Sprintf(" Defaults to %s.", field.Default)
			data.MarkdownDescription = data.MarkdownDescription + fmt.Sprintf(" Defaults to `%s`.", field.Default)
		case "bool":
			data.DefaultFunc = fmt.Sprintf("booldefault.StaticBool(%s)", field.Default)
			data.Description = data.Description + fmt.Sprintf(" Defaults to %s.", field.Default)
			data.MarkdownDescription = data.MarkdownDescription + fmt.Sprintf(" Defaults to `%s`.", field.Default)
		}
	} else {
		data.Optional = true
	}

	// Handle validators for enum fields (raw_values)
	if len(field.RawValues) > 0 && field.Type == "string" {
		data.HasValidators = true
		quoted := make([]string, len(field.RawValues))
		for i, v := range field.RawValues {
			quoted[i] = fmt.Sprintf("%q", v)
		}
		data.Validators = fmt.Sprintf("stringvalidator.OneOf(%s)", strings.Join(quoted, ", "))

		// Enhance descriptions with valid values
		data.Description = ensureTrailingPeriod(data.Description)
		data.MarkdownDescription = ensureTrailingPeriod(data.MarkdownDescription)
		valuesStr := strings.Join(field.RawValues, ", ")
		data.Description = data.Description + " Valid values: " + valuesStr + "."

		var mdValues []string
		for _, v := range field.RawValues {
			mdValues = append(mdValues, fmt.Sprintf("`%s`", v))
		}
		data.MarkdownDescription = data.MarkdownDescription + " Valid values: " + strings.Join(mdValues, ", ") + "."
	}

	return data
}

// lowercaseFirst returns the string with the first letter lowercased.
func lowercaseFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

// commonFields returns the common fields present in all resources.
func (g *Generator) commonFields() []FieldData {
	fields := []FieldData{
		{
			GoFieldName:         "ID",
			GoType:              "types.String",
			TfsdkTag:            "id",
			TfAttrName:          "id",
			SchemaAttrType:      "schema.StringAttribute",
			Computed:            true,
			Description:         fmt.Sprintf("Unique identifier for the %s", g.entityType),
			MarkdownDescription: fmt.Sprintf("Unique identifier for the %s", g.entityType),
			NeedsPlanMod:        true,
			APIFieldName:        "", // ID is handled separately
		},
		{
			GoFieldName:         "Name",
			GoType:              "types.String",
			TfsdkTag:            "name",
			TfAttrName:          "name",
			SchemaAttrType:      "schema.StringAttribute",
			Required:            true,
			Description:         fmt.Sprintf("Name of the %s", g.entityType),
			MarkdownDescription: fmt.Sprintf("Name of the %s", g.entityType),
			APIFieldName:        "", // Name is handled separately
		},
	}

	// For transforms, use "transform_type" instead of "connector"
	if g.entityType == "transform" {
		fields = append(fields, FieldData{
			GoFieldName:         "TransformType",
			GoType:              "types.String",
			TfsdkTag:            "transform_type",
			TfAttrName:          "transform_type",
			SchemaAttrType:      "schema.StringAttribute",
			Computed:            true,
			Description:         "Transform type",
			MarkdownDescription: "Transform type",
			NeedsPlanMod:        true,
			APIFieldName:        "", // TransformType is handled separately
		})
		fields = append(fields, tagsCommonField(g.entityType))
	} else {
		fields = append(fields, FieldData{
			GoFieldName:         "Connector",
			GoType:              "types.String",
			TfsdkTag:            "connector",
			TfAttrName:          "connector",
			SchemaAttrType:      "schema.StringAttribute",
			Computed:            true,
			Description:         "Connector type",
			MarkdownDescription: "Connector type",
			NeedsPlanMod:        true,
			APIFieldName:        "", // Connector is handled separately
		})
		status := FieldData{
			GoFieldName:         "ConnectorStatus",
			GoType:              "types.String",
			TfsdkTag:            "connector_status",
			TfAttrName:          "connector_status",
			SchemaAttrType:      "schema.StringAttribute",
			Computed:            true,
			Description:         connectorStatusDescription("connector", false, false),
			MarkdownDescription: connectorStatusDescription("connector", false, true),
			NeedsPlanMod:        false, // Status is volatile — always read fresh from API
			APIFieldName:        "",    // ConnectorStatus is handled separately
		}
		if g.apiSource {
			status.Description = connectorStatusDescription("API source", true, false)
			status.MarkdownDescription = connectorStatusDescription("API source", true, true)
		}
		fields = append(fields, status)
		cluster := FieldData{
			GoFieldName:         "KcClusterId",
			GoType:              "types.String",
			TfsdkTag:            "kc_cluster_id",
			TfAttrName:          "kc_cluster_id",
			SchemaAttrType:      "schema.StringAttribute",
			Optional:            true,
			Computed:            true,
			HasDefault:          true,
			DefaultFunc:         `stringdefault.StaticString("")`,
			Description:         "Kafka Connect cluster ID to deploy the connector to. Empty for default cluster.",
			MarkdownDescription: "Kafka Connect cluster ID to deploy the connector to. Empty for default cluster.",
			APIFieldName:        "", // KcClusterId is handled separately by base connector
		}
		if g.apiSource {
			cluster.Optional = false
			cluster.HasDefault = false
			cluster.DefaultFunc = ""
			cluster.Description = "API source cluster selected by Streamkap."
			cluster.MarkdownDescription = cluster.Description
			cluster.NeedsPlanMod = true
		}
		fields = append(fields, cluster)
		fields = append(fields, tagsCommonField(g.entityType))
		if !g.apiSource {
			fields = append(fields, extraConfigCommonField(g.entityType))
		}
	}

	return fields
}

// extraConfigCommonField declares `extra_config` on every source and
// destination but the API sources. The typed attributes come from
// configuration.latest.json alone, so a setting only the service's own mapping
// declares has no attribute; this carries it. The base connector does the API
// plumbing (APIFieldName intentionally empty). Sensitive as a whole because any
// key in it can be a credential.
func extraConfigCommonField(entityType string) FieldData {
	desc := "JSON object of extra connector settings, keyed by API setting name, for settings this " + entityType +
		" accepts in your Streamkap service but that have no attribute of their own. " +
		"A key that an attribute already sets is refused. A key that your service does not accept fails the plan " +
		"when the service's settings can be read; otherwise it may be ignored. " +
		"Removing a key clears that setting. Changing, adding or removing a key that can only be set when the " + entityType +
		" is created replaces the " + entityType + ", unless the " + entityType + " already runs with that value, " +
		"as on the first plan after an import; when its current value cannot be read, the plan updates in place and warns. " +
		"This value is sensitive: it will not appear in CLI output, and its string values are masked in debug logs. " +
		"So a plan does not say which key changed: a value the API stores in another form " +
		"shows as an update, and so does the first plan after an import."
	mdDesc := "JSON object of extra connector settings, keyed by API setting name, for settings this " + entityType +
		" accepts in your Streamkap service but that have no attribute of their own. Use `jsonencode`. " +
		"A key that an attribute already sets is refused. A key that your service does not accept fails the plan " +
		"when the service's settings can be read; otherwise it may be ignored. " +
		"Removing a key clears that setting. Changing, adding or removing a key that can only be set when the " + entityType +
		" is created replaces the " + entityType + ", unless the " + entityType + " already runs with that value, " +
		"as on the first plan after an import; when its current value cannot be read, the plan updates in place and warns.\n\n" +
		"Because the value is sensitive, a plan does not say which key changed: a value the API stores in another form " +
		"shows as an update, and so does the first plan after an import.\n\n" +
		"**Security:** This value is marked sensitive and will not appear in CLI output. " +
		"Debug logs mask its string values; numbers and booleans are not masked there."
	return FieldData{
		GoFieldName:         "ExtraConfig",
		GoType:              "jsontypes.Normalized",
		TfsdkTag:            "extra_config",
		TfAttrName:          "extra_config",
		SchemaAttrType:      "schema.StringAttribute",
		Optional:            true,
		Sensitive:           true,
		IsJSONType:          true,
		OwnBlock:            true,
		Description:         desc,
		MarkdownDescription: mdDesc,
		APIFieldName:        "", // Handled separately by base connector
	}
}

// tagsCommonField returns the FieldData for the `tags` attribute that every
// source/destination/transform shares. The actual API plumbing happens in the
// base connector/transform layer (APIFieldName intentionally empty); this only
// declares the model field + schema attribute so each generated resource gets
// it consistently. Default is empty (Optional+Computed with UseStateForUnknown
// to avoid spurious diffs when the backend echoes a server-managed list back).
func tagsCommonField(entityType string) FieldData {
	desc := "Optional set of tag IDs to apply to this " + entityType +
		". Use streamkap_tag (resource or data source) to obtain IDs. " +
		"Defaults to empty; the backend may attach tags out-of-band, in which case " +
		"the unset value is preserved on subsequent reads."
	mdDesc := "Optional set of tag IDs to apply to this " + entityType +
		". Use `streamkap_tag` (resource or data source) to obtain IDs. " +
		"Defaults to empty; the backend may attach tags out-of-band, in which case " +
		"the unset value is preserved on subsequent reads."
	return FieldData{
		GoFieldName:         "Tags",
		GoType:              "types.Set",
		TfsdkTag:            "tags",
		TfAttrName:          "tags",
		SchemaAttrType:      "schema.SetAttribute",
		Optional:            true,
		Computed:            true,
		IsSetType:           true,
		NeedsPlanMod:        true,
		Description:         desc,
		MarkdownDescription: mdDesc,
		APIFieldName:        "", // Handled separately by base connector/transform
	}
}

// isPortField returns true if the field name indicates it's a port field.
// Port fields should use Int64 type for better UX.
func isPortField(tfAttrName string) bool {
	return tfAttrName == "port" ||
		strings.HasSuffix(tfAttrName, "_port")
}

// isSecretField returns true if the field name indicates a credential that must
// be Sensitive regardless of what the backend spec says.
//
// The webhook plugins declare `api.key` with neither `encrypt: true` nor
// `control: "password"`, so IsSensitive() reports false and the key would be
// printed in plan output and logs. The same is true of the http-sink's
// `http.headers.authorization`, which carries the literal header value
// ("Bearer <token>"). This has regressed in the backend more than once, and
// hand-patching the generated files loses the fix on the next regen.
//
// The AWS credential names are here for the same reason. `aws_access_key_id`
// arrives with `encrypt: true` on the DynamoDB source but without it on the S3,
// Starburst and R2 destinations, so the same credential was masked on one
// connector and printed in plan output on three others. The secret halves
// (`aws_secret_access_key`, `aws_secret_key`) do carry `encrypt: true` today;
// they are listed anyway so that dropping the flag upstream cannot silently
// downgrade them.
//
// NetSuite token-based auth ships `consumer_key` and `token_id` unflagged
// while their `_secret` halves are encrypted; the pairs are credentials, so the
// identifier halves are kept out of plan output too.
//
// Matching is deliberately narrow: an exact name or an underscore-suffixed
// name. `api_key_enabled` is a flag, `http_authorization_type` is an enum, and
// `oauth2_access_token_url` is an endpoint — none are secrets.
// rewrittenDefaultNames are fields whose declared default the backend does not
// actually store, so emitting it as a client-side default makes Terraform plan a
// value the apply can never produce.
//
// `file.name.template` is declared as "{{topic}}-{{partition}}-{{start_offset}}"
// by the object-storage sinks (s3, gcs, r2, azblob, starburst), but the Aiven
// sink appends the extension it derives from the output format and compression,
// and stores "{{topic}}-{{partition}}-{{start_offset}}.json.gz". A fresh create
// therefore died with "Provider produced inconsistent result after apply:
// .file_name_template: was cty.StringVal("…start_offset}}"), but now
// cty.StringVal("…start_offset}}.json.gz")".
//
// It went unnoticed because Create used to adopt an existing record on a name
// collision, and the acceptance fixtures reused one long-lived destination whose
// stored template already matched. Creating one from scratch — which is what a
// real user does — always failed.
//
// Dropping the client-side default lets the backend's value stand. A user who
// sets the template explicitly still plans a value the backend will rewrite;
// that is a narrower, backend-side contract problem, tracked separately.
//
// `streamkap.extra.dbnames.key.field` (postgresql source) defaults to "_streamkap_source_db" only while
// `streamkap.extra.dbnames` is set; otherwise the backend drops it. A client-side default would also plan an
// update on every source created before the attribute existed, whose state holds null.
var rewrittenDefaultNames = []string{
	"file_name_template",
	"streamkap_extra_dbnames_key_field",
}

func isRewrittenDefault(tfAttrName string) bool {
	return slices.Contains(rewrittenDefaultNames, tfAttrName)
}

var forcedSecretNames = []string{
	"api_key",
	"authorization",
	"access_key_id",
	"secret_access_key",
	"secret_key",
	"consumer_key",
	"token_id",
}

func isSecretField(tfAttrName string) bool {
	for _, secret := range forcedSecretNames {
		if tfAttrName == secret || strings.HasSuffix(tfAttrName, "_"+secret) {
			return true
		}
	}
	return false
}

// entryToFieldData converts a ConfigEntry to FieldData.
func (g *Generator) entryToFieldData(entry *ConfigEntry) FieldData {
	tfAttrName := entry.TerraformAttributeName()
	goFieldName := toPascalCase(tfAttrName)

	// Check if this is a port field that should be Int64
	forceInt64 := isPortField(tfAttrName)

	field := FieldData{
		GoFieldName:     goFieldName,
		GoType:          string(entry.TerraformType()),
		TfsdkTag:        tfAttrName,
		TfAttrName:      tfAttrName,
		Description:     entry.Description,
		Sensitive:       entry.IsSensitive() || isSecretField(tfAttrName),
		APIFieldName:    entry.Name,
		RequiresReplace: entry.IsSetOnce(),
	}

	// Override type for port fields
	if forceInt64 {
		field.GoType = string(TerraformTypeInt64)
	}

	// Use display name as description if description is empty
	if field.Description == "" {
		field.Description = entry.DisplayName
	}

	// Initialize MarkdownDescription from Description
	field.MarkdownDescription = field.Description

	// Determine schema attribute type (respecting port field override)
	if forceInt64 {
		field.SchemaAttrType = "schema.Int64Attribute"
	} else {
		switch entry.TerraformType() {
		case TerraformTypeString:
			field.SchemaAttrType = "schema.StringAttribute"
		case TerraformTypeInt64:
			field.SchemaAttrType = "schema.Int64Attribute"
		case TerraformTypeBool:
			field.SchemaAttrType = "schema.BoolAttribute"
		case TerraformTypeList:
			field.SchemaAttrType = "schema.ListAttribute"
			field.GoType = "types.List"
			field.IsListType = true // Flag for template to add ElementType
		case TerraformTypeJSON:
			field.SchemaAttrType = "schema.StringAttribute"
			field.GoType = "jsontypes.Normalized"
			field.IsJSONType = true // Flag for template to add CustomType
		}
	}

	// Determine Required/Optional/Computed.
	// Conditionally-visible fields (e.g. ssh_host only applies when ssh_enabled=true)
	// must be Optional in the Terraform schema — making them always-Required would
	// break plans that don't enable the gating flag. The backend enforces the
	// conditional requirement at the API layer.
	if entry.IsBackendDerived() {
		// Backend derives this value from another field at apply time (e.g.
		// mongodb_connection_hostname is computed by `get_mongodb_connection_hostname`
		// from the user's mongodb_connection_string). Preserving prior state here
		// would lock the plan to the old hostname while the backend writes back a
		// new value after the connection string changes.
		//
		// Optional+Computed preserves configurations that already supply the exact
		// derived value. Omitting UseStateForUnknown lets Terraform accept a new
		// value when the configuration it is derived from changes.
		field.Optional = true
		field.Computed = true
	} else if entry.APIFormShow && !entry.HasDefault() {
		// Shown only for one auth mode or toggle, so it is routinely unset.
		// Without UseStateForUnknown every unrelated update replans it unknown.
		// One with a form default (TikTok environment) takes the HasDefault
		// branch below: the backend stores that default in every mode, so the
		// plan must carry it whenever the configuration leaves the field out.
		field.Optional = true
		field.Computed = true
		field.NeedsPlanMod = true
	} else if entry.IsReadOnly() {
		// The backend also uses readonly as a UI hint for fields that its API
		// accepts, such as an SSH public key or S3 topic selection. Preserve
		// their established Terraform configurability.
		field.Optional = true
		field.Computed = true
		field.NeedsPlanMod = true
	} else if entry.IsRequired() && !entry.HasDefault() && !entry.IsConditional() {
		field.Required = true
	} else if entry.HasPlaceholderDefault() {
		// Placeholder-string defaults (e.g. "<SSH.PUBLIC.KEY>", "<API_KEY>")
		// are resolved by the backend at apply time, so the plan value
		// won't match the applied value. Skip the Default and use
		// UseStateForUnknown to keep the planned value stable across runs.
		// See GitHub issue #72.
		field.Optional = true
		field.Computed = true
		field.NeedsPlanMod = true
	} else if isRewrittenDefault(tfAttrName) {
		// Same symptom as the placeholder case, but the value is *derived from
		// other attributes*, so it must NOT be pinned with UseStateForUnknown:
		// file_name_template gains the extension the sink computes from the
		// output format and compression, so flipping file_compression_type from
		// "gzip" to "none" changes it. UseStateForUnknown would plan the stale
		// ".json.gz" from state while the apply produces ".json", and Terraform
		// would reject the update the same way it rejected the create.
		//
		// Planning it unknown lets the backend's value stand on both create and
		// update. It shows as "(known after apply)" whenever an input it derives
		// from changes, which is honest: the provider genuinely cannot predict it.
		field.Optional = true
		field.Computed = true
		field.NeedsPlanMod = false
	} else if entry.HasDefault() {
		field.Optional = true
		field.Computed = true
		field.DefaultFunc = g.defaultFunc(entry, forceInt64)
		// Only set HasDefault if we actually have a default function
		// (list types don't have simple defaults like strings/ints/bools)
		if field.DefaultFunc != "" {
			field.HasDefault = true
			field.NeedsPlanMod = false // Fields with defaults don't need UseStateForUnknown

			// Capture default value and enhance descriptions
			field.Description = ensureTrailingPeriod(field.Description)
			field.MarkdownDescription = ensureTrailingPeriod(field.MarkdownDescription)
			if forceInt64 {
				// Port fields: parse string default as int64
				defaultVal := entry.GetDefaultInt64()
				field.Description = field.Description + fmt.Sprintf(" Defaults to %d.", defaultVal)
				field.MarkdownDescription = field.MarkdownDescription + fmt.Sprintf(" Defaults to `%d`.", defaultVal)
			} else {
				switch entry.TerraformType() {
				case TerraformTypeString:
					defaultVal := entry.GetDefaultString()
					field.Description = field.Description + fmt.Sprintf(" Defaults to %q.", defaultVal)
					if defaultVal == "" {
						field.MarkdownDescription += " Defaults to an empty string."
					} else {
						field.MarkdownDescription += fmt.Sprintf(" Defaults to `%s`.", defaultVal)
					}
				case TerraformTypeInt64:
					defaultVal := entry.GetDefaultInt64()
					field.Description = field.Description + fmt.Sprintf(" Defaults to %d.", defaultVal)
					field.MarkdownDescription = field.MarkdownDescription + fmt.Sprintf(" Defaults to `%d`.", defaultVal)
				case TerraformTypeBool:
					defaultVal := entry.GetDefaultBool()
					field.Description = field.Description + fmt.Sprintf(" Defaults to %t.", defaultVal)
					field.MarkdownDescription = field.MarkdownDescription + fmt.Sprintf(" Defaults to `%t`.", defaultVal)
				}
			}
		}
	} else if g.apiSource {
		// An API-source update replaces the whole config and the backend
		// backfills nothing, so null means unset: a user can clear the field
		// by removing it.
		field.Optional = true
	} else {
		// required: false, no static default, no placeholder.
		// These fields must still be Computed, because the Streamkap backend
		// may dynamically backfill a value at apply time based on cross-resource
		// state (see app/destinations/dynamic_utils.py for concrete examples —
		// e.g. `transforms.MarkColumnsAsOptional.fields.include.list` is
		// auto-set to "*" when the paired source is DynamoDB/MongoDB/DocumentDB
		// and the destination isn't a blob store).
		//
		// Without Computed, a user who plans `field = null` while state holds
		// the backend-backfilled value sees:
		//   "planned set element null, but now StringVal(...)"
		// which surfaces to users as "Provider produced inconsistent result
		// after apply" (GitHub issue #80).
		//
		// With Optional + Computed + UseStateForUnknown:
		//   - User may explicitly set the value — planner uses their value.
		//   - User omits — planner preserves existing state (no spurious diff
		//     on refresh, no "inconsistent result" when backend backfills).
		//   - User removes a previously-set value — planner treats as unchanged
		//     rather than attempting to null-out a backend-managed field.
		field.Optional = true
		field.Computed = true
		field.NeedsPlanMod = true
	}

	// Handle validators for enum fields. multi-select is as enum-shaped as
	// one-select — it just constrains every element of a list instead of a
	// single string — so both get a validator and the same "Valid values" docs.
	isEnum := entry.Value.Control == "one-select" || entry.Value.Control == "multi-select"
	if isEnum && len(entry.GetRawValues()) > 0 {
		field.HasValidators = true
		if entry.Value.Control == "multi-select" {
			field.Validators = fmt.Sprintf("listvalidator.ValueStringsAre(%s)", g.oneOfValidator(entry))
		} else {
			field.Validators = g.oneOfValidator(entry)
		}

		// Enhance descriptions with valid values
		field.Description = ensureTrailingPeriod(field.Description)
		field.MarkdownDescription = ensureTrailingPeriod(field.MarkdownDescription)
		values := entry.GetRawValues()
		valuesStr := strings.Join(values, ", ")
		field.Description = field.Description + " Valid values: " + valuesStr + "."

		// Build markdown list for MarkdownDescription
		var mdValues []string
		for _, v := range values {
			mdValues = append(mdValues, fmt.Sprintf("`%s`", v))
		}
		field.MarkdownDescription = field.MarkdownDescription + " Valid values: " + strings.Join(mdValues, ", ") + "."
	}
	if field.IsListType && entry.APIFormMinItems > 0 {
		if field.HasValidators {
			field.Validators += ", "
		}
		field.HasValidators = true
		field.Validators += fmt.Sprintf("listvalidator.SizeAtLeast(%d)", entry.APIFormMinItems)
		minimum := fmt.Sprintf("%d items", entry.APIFormMinItems)
		if entry.APIFormMinItems == 1 {
			minimum = "one item"
		}
		field.Description = ensureTrailingPeriod(field.Description) + " Requires at least " + minimum + "."
		field.MarkdownDescription = ensureTrailingPeriod(field.MarkdownDescription) + " Requires at least " + minimum + "."
	}

	// Handle slider validators (int64 bounds). Min and Max are independently
	// optional upstream, so a one-sided slider still gets the bound it declares.
	// API-source forms carry the backend's minimum/maximum on plain number inputs.
	if entry.Value.Control == "slider" || (g.apiSource && entry.TerraformType() == TerraformTypeInt64) {
		if v := g.rangeValidator(entry); v != "" {
			field.HasValidators = true
			field.Validators = v
		}
	}

	// Add security note for sensitive fields
	if field.Sensitive {
		field.Description = field.Description + " This value is sensitive and will not appear in logs or CLI output."
		field.MarkdownDescription = field.MarkdownDescription + "\n\n**Security:** This value is marked sensitive and will not appear in CLI output or logs."
	}

	return field
}

// defaultFunc generates the default function call for a config entry.
// If forceInt64 is true, treats the default as int64 even if backend stores it as string.
func (g *Generator) defaultFunc(entry *ConfigEntry, forceInt64 bool) string {
	if forceInt64 {
		return g.int64DefaultFunc(entry)
	}
	switch entry.TerraformType() {
	case TerraformTypeString:
		return fmt.Sprintf("stringdefault.StaticString(%q)", entry.GetDefaultString())
	case TerraformTypeInt64:
		return g.int64DefaultFunc(entry)
	case TerraformTypeBool:
		return g.boolDefaultFunc(entry)
	default:
		return ""
	}
}

// boolDefaultFunc emits a Bool default. As with Int64, the backend can store the
// default as a string, which GetDefaultBool parses; a non-boolean string would
// silently collapse to false and ship a wrong default, so warn at generation
// time instead of failing quietly.
func (g *Generator) boolDefaultFunc(entry *ConfigEntry) string {
	if entry.BoolDefaultIsUnparseableString() {
		fmt.Printf("Warning: %s has non-boolean default %q for a Bool field; emitting false\n", entry.Name, entry.GetDefaultString())
	}
	return fmt.Sprintf("booldefault.StaticBool(%t)", entry.GetDefaultBool())
}

// int64DefaultFunc emits an Int64 default. The backend stores number/slider
// defaults as strings, which GetDefaultInt64 parses; a non-numeric string would
// silently collapse to 0 and ship a wrong default, so warn at generation time
// instead of failing quietly.
func (g *Generator) int64DefaultFunc(entry *ConfigEntry) string {
	if entry.Int64DefaultIsUnparseableString() {
		fmt.Printf("Warning: %s has non-numeric default %q for an Int64 field; emitting 0\n", entry.Name, entry.GetDefaultString())
	}
	return fmt.Sprintf("int64default.StaticInt64(%d)", entry.GetDefaultInt64())
}

// oneOfValidator generates a OneOf validator for select fields.
func (g *Generator) oneOfValidator(entry *ConfigEntry) string {
	values := entry.GetRawValues()
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = fmt.Sprintf("%q", v)
	}
	return fmt.Sprintf("stringvalidator.OneOf(%s)", strings.Join(quoted, ", "))
}

// rangeValidator generates the bounds validator for a slider field. Min and Max
// are independently optional in the backend spec: a slider with only a floor
// gets AtLeast, only a ceiling gets AtMost, both get Between. Returns "" when
// the slider declares no bounds at all.
func (g *Generator) rangeValidator(entry *ConfigEntry) string {
	hasMin := entry.Value.Min != nil
	hasMax := entry.Value.Max != nil
	switch {
	case hasMin && hasMax:
		return fmt.Sprintf("int64validator.Between(%d, %d)", entry.GetSliderMin(), entry.GetSliderMax())
	case hasMin:
		return fmt.Sprintf("int64validator.AtLeast(%d)", entry.GetSliderMin())
	case hasMax:
		return fmt.Sprintf("int64validator.AtMost(%d)", entry.GetSliderMax())
	default:
		return ""
	}
}

// generateFile renders the template and writes to the output file.
func (g *Generator) generateFile(outputPath string, data *TemplateData) error {
	tmpl, err := template.New("schema").Funcs(template.FuncMap{
		"isCommonField": func(name string) bool {
			return name == "id" || name == "name" || name == "connector" || name == "transform_type"
		},
	}).Parse(schemaTemplate)
	if err != nil {
		return fmt.Errorf("failed to parse template: %w", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return fmt.Errorf("failed to execute template: %w", err)
	}

	// Format the generated code
	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		// Write unformatted for debugging.
		// #nosec G306 -- generated Go source committed to the repo; 0600 would
		// make it readable only by whoever ran codegen.
		if writeErr := os.WriteFile(outputPath+".unformatted", buf.Bytes(), 0644); writeErr != nil {
			return fmt.Errorf("failed to format generated code: %w (and failed to write unformatted: %v)", err, writeErr)
		}
		return fmt.Errorf("failed to format generated code (see %s.unformatted): %w", outputPath, err)
	}

	// #nosec G306 -- see above; these are committed source files.
	if err := os.WriteFile(outputPath, formatted, 0644); err != nil {
		return fmt.Errorf("failed to write %s: %w", outputPath, err)
	}

	return nil
}

// capitalizeFirst capitalizes the first letter of a string.
func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// toPascalCase converts a snake_case string to PascalCase.
// Also handles hyphens by replacing them with underscores first.
func toPascalCase(s string) string {
	// Replace hyphens with underscores for consistent splitting
	s = strings.ReplaceAll(s, "-", "_")
	parts := strings.Split(s, "_")
	for i, part := range parts {
		if part == "" {
			continue
		}
		// Handle common abbreviations
		upper := strings.ToUpper(part)
		if upper == "ID" || upper == "SSH" || upper == "SSL" || upper == "DB" || upper == "URL" || upper == "API" || upper == "AWS" || upper == "ARN" || upper == "SQL" || upper == "QA" {
			parts[i] = upper
		} else {
			parts[i] = capitalizeFirst(part)
		}
	}
	return strings.Join(parts, "")
}

// articleFor returns "an" if the display name starts with a vowel sound, "a" otherwise.
func articleFor(name string) string {
	if name == "" {
		return "a"
	}
	// Words that start with a vowel sound when spoken
	// "HTTP" → "aitch", "S3" → "ess", etc.
	vowelSoundPrefixes := []string{
		"AlloyDB", "Azure", "ElasticSearch", "Enrich", "HTTP",
		"Iceberg", "Oracle", "S3", "Un-Nesting",
	}
	for _, prefix := range vowelSoundPrefixes {
		if strings.HasPrefix(name, prefix) {
			return "an"
		}
	}
	return "a"
}

// ensureTrailingPeriod trims whitespace and appends a period if the string
// doesn't already end with one.
func ensureTrailingPeriod(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// connectorDocURLs maps connector codes to their specific documentation pages.
var connectorDocURLs = map[string]string{
	"postgresql":    "https://docs.streamkap.com/postgresql-source-faq",
	"mysql":         "https://docs.streamkap.com/mysql-source-faq",
	"mongodb":       "https://docs.streamkap.com/mongodb-atlas",
	"mongodbhosted": "https://docs.streamkap.com/mongodb-1",
	"dynamodb":      "https://docs.streamkap.com/dynamodb-source",
	"sqlserver":     "https://docs.streamkap.com/sql-server-source-faq",
	"oracle":        "https://docs.streamkap.com/oracle-source-faq",
	"oracleaws":     "https://docs.streamkap.com/amazon-rds-oracle",
	"snowflake":     "https://docs.streamkap.com/snowflake",
	"clickhouse":    "https://docs.streamkap.com/clickhouse",
	"weaviate":      "https://docs.streamkap.com/weaviate",
	"kafka":         "https://docs.streamkap.com/kafka-to-kafka",
}

const defaultDocURL = "https://docs.streamkap.com/streamkap-provider-for-terraform"

// schemaTemplate is the Go template for generating schema files.
const schemaTemplate = `// Code generated by tfgen. DO NOT EDIT.

package {{ .PackageName }}

import (
{{- range .Imports }}
	"{{ . }}"
{{- end }}
)

{{- /* Generate nested model types for map fields */ -}}
{{- range .NestedModels }}

type {{ .ModelName }} struct {
{{- range .Fields }}
	{{ .GoFieldName }} {{ .GoType }} ` + "`" + `tfsdk:"{{ .TfsdkTag }}"` + "`" + `
{{- end }}
}
{{- end }}

// {{ .ModelName }} is the Terraform model for the {{ .ConnectorCode }} {{ .EntityType }}.
type {{ .ModelName }} struct {
{{- range .Fields }}
{{- if not .OwnBlock }}
	{{ .GoFieldName }} {{ .GoType }} ` + "`" + `tfsdk:"{{ .TfsdkTag }}"` + "`" + `
{{- end }}
{{- end }}
{{- range .MapFields }}
	{{ .GoFieldName }} {{ .GoType }} ` + "`" + `tfsdk:"{{ .TfsdkTag }}"` + "`" + `
{{- end }}
{{- if eq .EntityType "transform" }}
	ImplementationJSON jsontypes.Normalized ` + "`" + `tfsdk:"implementation_json"` + "`" + `
	Deploy             types.Bool           ` + "`" + `tfsdk:"deploy"` + "`" + `
	ReplayWindow       types.String         ` + "`" + `tfsdk:"replay_window"` + "`" + `
	ConnectorStatus    types.String         ` + "`" + `tfsdk:"connector_status"` + "`" + `
{{- end }}
	Timeouts timeouts.Value ` + "`" + `tfsdk:"timeouts"` + "`" + `
{{- range .Fields }}
{{- if .OwnBlock }}

	{{ .GoFieldName }} {{ .GoType }} ` + "`" + `tfsdk:"{{ .TfsdkTag }}"` + "`" + `
{{- end }}
{{- end }}
}

// {{ .SchemaFuncName }} returns the Terraform schema for the {{ .ConnectorCode }} {{ .EntityType }}.
func {{ .SchemaFuncName }}() schema.Schema {
	return schema.Schema{
		{{- if .APISource }}
		Description:         "Manages {{ .Article }} {{ .DisplayName }} API source connector. Send its topics to destinations with streamkap_topic_destination.",
		MarkdownDescription: "Manages {{ .Article }} **{{ .DisplayName }} API source connector**.\n\n" +
			"Send its topics to destinations with **streamkap_topic_destination**; API sources do not use streamkap_pipeline. " +
			"Route every resource with for_each over resources: the source cannot be destroyed while any of its topics is still sent.\n\n" +
			"[Documentation]({{ .DocURL }})",
		{{- else }}
		Description:         "Manages {{ .Article }} {{ .DisplayName }} {{ .EntityType }} connector. Use with streamkap_pipeline to build data pipelines.",
		MarkdownDescription: "Manages {{ .Article }} **{{ .DisplayName }} {{ .EntityType }} connector**.\n\n" +
			"This resource creates and manages {{ .Article }} {{ .DisplayName }} {{ .EntityType }} for Streamkap data pipelines. " +
			"Use with **streamkap_pipeline** to connect sources to destinations.\n\n" +
			"[Documentation]({{ .DocURL }})",
		{{- end }}
		Attributes: map[string]schema.Attribute{
{{- range .Fields }}
			"{{ .TfAttrName }}": {{ .SchemaAttrType }}{
{{- if .Required }}
				Required:            true,
{{- end }}
{{- if .Optional }}
				Optional:            true,
{{- end }}
{{- if .Computed }}
				Computed:            true,
{{- end }}
{{- if or .IsListType .IsSetType }}
				ElementType:         types.StringType,
{{- end }}
{{- if .IsJSONType }}
				CustomType:          jsontypes.NormalizedType{},
{{- end }}
{{- if .Sensitive }}
				Sensitive:           true,
{{- end }}
{{- if .Description }}
				Description:         {{ printf "%q" .Description }},
				MarkdownDescription: {{ printf "%q" .MarkdownDescription }},
{{- end }}
{{- if .HasDefault }}
				Default:             {{ .DefaultFunc }},
{{- end }}
{{- if .HasValidators }}
				Validators: []validator.{{ if eq .SchemaAttrType "schema.StringAttribute" }}String{{ else if eq .SchemaAttrType "schema.Int64Attribute" }}Int64{{ else if eq .SchemaAttrType "schema.BoolAttribute" }}Bool{{ else if eq .SchemaAttrType "schema.ListAttribute" }}List{{ end }}{
					{{ .Validators }},
				},
{{- end }}
{{- if or .NeedsPlanMod .RequiresReplace }}
				PlanModifiers: []planmodifier.{{ if eq .SchemaAttrType "schema.StringAttribute" }}String{{ else if eq .SchemaAttrType "schema.Int64Attribute" }}Int64{{ else if eq .SchemaAttrType "schema.BoolAttribute" }}Bool{{ else if eq .SchemaAttrType "schema.SetAttribute" }}Set{{ else if eq .SchemaAttrType "schema.ListAttribute" }}List{{ end }}{
{{- if .NeedsPlanMod }}
					{{ if eq .SchemaAttrType "schema.StringAttribute" }}stringplanmodifier{{ else if eq .SchemaAttrType "schema.Int64Attribute" }}int64planmodifier{{ else if eq .SchemaAttrType "schema.BoolAttribute" }}boolplanmodifier{{ else if eq .SchemaAttrType "schema.SetAttribute" }}setplanmodifier{{ else if eq .SchemaAttrType "schema.ListAttribute" }}listplanmodifier{{ end }}.UseStateForUnknown(),
{{- end }}
{{- if .RequiresReplace }}
					{{ if eq .SchemaAttrType "schema.StringAttribute" }}stringplanmodifier{{ else if eq .SchemaAttrType "schema.Int64Attribute" }}int64planmodifier{{ else if eq .SchemaAttrType "schema.BoolAttribute" }}boolplanmodifier{{ else if eq .SchemaAttrType "schema.SetAttribute" }}setplanmodifier{{ else if eq .SchemaAttrType "schema.ListAttribute" }}listplanmodifier{{ end }}.RequiresReplace(),
{{- end }}
				},
{{- end }}
			},
{{- end }}
{{- /* Generate map field schema attributes. These stay Optional-only; see the
      long comment in the map-override branch of generateConnector for why
      Computed was reverted for map_string / map_nested. */ -}}
{{- range .MapFields }}
{{- if .IsNested }}
			"{{ .TfAttrName }}": schema.MapNestedAttribute{
				Optional: {{ .Optional }},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
{{- range .NestedAttributes }}
						"{{ .TfAttrName }}": {{ .SchemaAttrType }}{
{{- if .Optional }}
							Optional: true,
{{- end }}
{{- if .Required }}
							Required: true,
{{- end }}
{{- if .HasValidators }}
							Validators: []validator.{{ if eq .SchemaAttrType "schema.StringAttribute" }}String{{ else if eq .SchemaAttrType "schema.Int64Attribute" }}Int64{{ else if eq .SchemaAttrType "schema.BoolAttribute" }}Bool{{ end }}{
								{{ .Validators }},
							},
{{- end }}
						},
{{- end }}
					},
				},
				Description:         {{ printf "%q" .Description }},
				MarkdownDescription: {{ printf "%q" .MarkdownDescription }},
			},
{{- else }}
			"{{ .TfAttrName }}": schema.MapAttribute{
				Optional:            {{ .Optional }},
				ElementType:         types.StringType,
				Description:         {{ printf "%q" .Description }},
				MarkdownDescription: {{ printf "%q" .MarkdownDescription }},
			},
{{- end }}
{{- end }}
		},
	}
}

// {{ .FieldMappingsName }} maps Terraform attribute names to API field names.
var {{ .FieldMappingsName }} = map[string]string{
{{- range .Fields }}
{{- if .APIFieldName }}
	"{{ .TfAttrName }}": "{{ .APIFieldName }}",
{{- end }}
{{- end }}
{{- range .MapFields }}
{{- if .APIFieldName }}
	"{{ .TfAttrName }}": "{{ .APIFieldName }}",
{{- end }}
{{- end }}
}
{{- if .APISource }}

// {{ .EntityTypeCap }}{{ .ConnectorCodeCap }}APISource is the {{ .ConnectorCode }} API source's generated contract.
var {{ .EntityTypeCap }}{{ .ConnectorCodeCap }}APISource = APISource{
	Code:          {{ printf "%q" .ConnectorCode }},
	DisplayName:   {{ printf "%q" .DisplayName }},
	Schema:        {{ .SchemaFuncName }},
	FieldMappings: {{ .FieldMappingsName }},
	NewModel:      func() any { return &{{ .ModelName }}{} },
	AuthModeField: {{ printf "%q" .APIAuthModeField }},
	Conditions: []APICondition{
{{- range .APIConditions }}
		{Field: {{ printf "%q" .Field }}, ConditionField: {{ printf "%q" .ConditionField }}, ConditionValues: []string{ {{- range $i, $v := .ConditionValues }}{{ if $i }}, {{ end }}{{ printf "%q" $v }}{{ end -}} }, ConditionDefault: {{ printf "%q" .ConditionDefault }}, Required: {{ .Required }}},
{{- end }}
	},
	Dependencies: []APIDependency{
{{- range .APIDependencies }}
		{Field: {{ printf "%q" .Field }}, Requires: []string{ {{- range $i, $v := .Requires }}{{ if $i }}, {{ end }}{{ printf "%q" $v }}{{ end -}} }},
{{- end }}
	},
	Requirements: []APIRequirement{
{{- range .APIRequirements }}
		{Field: {{ printf "%q" .Field }}, ConditionField: {{ printf "%q" .ConditionField }}, ConditionValues: []string{ {{- range $i, $v := .ConditionValues }}{{ if $i }}, {{ end }}{{ printf "%q" $v }}{{ end -}} }, UnsetHolds: {{ .UnsetHolds }}, Otherwise: {{ .Otherwise }}, HasMinimum: {{ .HasMinimum }}, Minimum: {{ .Minimum }}, HasMaximum: {{ .HasMaximum }}, Maximum: {{ .Maximum }}},
{{- end }}
	},
	OAuth: APIOAuth{AuthModeField: {{ printf "%q" .APIOAuth.AuthModeField }}, AuthModeDefault: {{ printf "%q" .APIOAuth.AuthModeDefault }}, HostField: {{ printf "%q" .APIOAuth.HostField }}, HostScopeField: {{ printf "%q" .APIOAuth.HostScopeField }}, Flows: []APIOAuthFlow{
{{- range .APIOAuth.Flows }}
		{AuthModeValue: {{ printf "%q" .AuthModeValue }}, ConnectCommand: {{ printf "%q" .ConnectCommand }}, BrowserPicker: {{ .BrowserPicker }}},
{{- end }}
	}},
}
{{- end }}
`

// connectorStatusDescription lists the values the backend reports as connector_status. While a change made
// with wait=false is still being applied, the backend reports the pending desired state instead of the live one.
func connectorStatusDescription(subject string, apiSource, markdown bool) string {
	values := []string{"Active", "Paused", "Stopped", "Broken", "Starting", "Unassigned", "Unknown"}
	if apiSource {
		values = slices.Insert(values, 4, "Throttled")
	}
	pending := []string{"Pending", "Pending Update", "Pending Delete", "Pending Stop", "Pending Pause", "Pending Resume", "Pending Restart"}
	list := func(vs []string) string {
		if !markdown {
			return strings.Join(vs, ", ")
		}
		return "`" + strings.Join(vs, "`, `") + "`"
	}
	text := "Current status of the " + subject + ". Refreshed on each plan/apply. Values: " + list(values) + "."
	if apiSource {
		text += " Throttled means the vendor's rate limit or quota is used up, or the source reached its own quota threshold; it raises no alert and the source resumes by itself once the quota resets."
	}
	return text + " A refresh while a change is still being applied can report the pending action instead: " + list(pending) + "."
}
