// Package main provides the tfgen CLI tool for generating Terraform provider
// schemas from Streamkap backend configuration.latest.json files.
//
// # Parser Module (parser.go)
//
// This file implements the configuration parser that reads backend JSON schemas
// and extracts field metadata for Terraform schema generation.
//
// # Input Format
//
// The parser reads configuration.latest.json files from the backend repository.
// Each file defines a connector's configuration fields:
//
//	{
//	  "display_name": "PostgreSQL",
//	  "config": [
//	    {
//	      "name": "database.hostname.user.defined",
//	      "user_defined": true,
//	      "required": true,
//	      "value": {"control": "string", "type": "raw"}
//	    }
//	  ]
//	}
//
// # Key Data Structures
//
// ConnectorConfig: Top-level structure containing display name and config array.
//
// ConfigEntry: Individual configuration field with name, user_defined flag,
// required status, display settings, and value metadata.
//
// ValueObject: Field value metadata including control type (string, one-select,
// toggle, slider, password), default values, validation constraints (min/max/step
// for sliders), and raw_values for select options.
//
// Condition: Conditional visibility rules (EQ, NE, IN operators) for fields
// that depend on other field values.
//
// # Type Mapping
//
// The TerraformType method maps backend controls to Terraform types:
//   - string, password, textarea, datetime, one-select, code-editor → types.String
//   - number, slider → types.Int64
//   - boolean, toggle → types.Bool
//   - multi-select → types.List[types.String]
//   - json → jsontypes.Normalized
//
// Unsupported controls are rejected before template generation.
//
// # User-Defined Field Filtering
//
// Only fields with user_defined=true are exposed in Terraform schemas.
// Dynamic/computed fields (user_defined=false) are handled by the backend
// and excluded from user input.
//
// # Attribute Naming
//
// TerraformAttributeName converts backend names to Terraform conventions:
//   - Strips ".user.defined" suffix
//   - Replaces dots and hyphens with underscores
//   - Example: "database.hostname.user.defined" → "database_hostname"
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ConnectorConfig represents the top-level structure of a configuration.latest.json file.
type ConnectorConfig struct {
	DisplayName           string           `json:"display_name"`
	Description           string           `json:"description,omitempty"`
	SchemaLevels          []string         `json:"schema_levels,omitempty"`
	DebeziumConnectorName string           `json:"debezium_connector_name,omitempty"`
	Serialisation         string           `json:"serialisation,omitempty"`
	Metrics               []Metric         `json:"metrics,omitempty"`
	Config                []ConfigEntry    `json:"config"`
	APISource             bool             `json:"api_source,omitempty"`
	APIConditions         []APICondition   `json:"-"`
	APIDependencies       []APIDependency  `json:"-"`
	APIRequirements       []APIRequirement `json:"-"`
	APIOAuth              APIOAuth         `json:"-"`
	APIAuthModeField      string           `json:"-"`
	// ComingSoon, when true, marks this connector as not yet generally available
	// on the backend. Such connectors are visible in the UI but not actually
	// deployable; we skip generating Terraform resources for them so users
	// don't get a schema that always errors at apply time.
	ComingSoon bool `json:"coming_soon,omitempty"`
}

// APICondition is an API-source field the form shows only while its condition
// field holds one of ConditionValues (ConditionDefault when unset). Required
// fields must be set whenever they are shown.
type APICondition struct {
	Field            string
	ConditionField   string
	ConditionValues  []string
	ConditionDefault string
	Required         bool
}

// APIDependency is a field that, when set, needs every field in Requires set
// too (JSON Schema dependentRequired).
type APIDependency struct {
	Field    string
	Requires []string
}

// APIRequirement is a field the form requires by a JSON-schema if/then/else
// rule on ConditionField: while the condition holds (ConditionField equals
// one of ConditionValues, or a list ConditionField contains one), or, with
// Otherwise, while it does not. UnsetHolds is whether the condition holds
// while ConditionField is unset: by the form's default when it has one.
type APIRequirement struct {
	Field           string
	ConditionField  string
	ConditionValues []string
	UnsetHolds      bool
	Otherwise       bool
	// Minimum and Maximum bound a numeric Field while the rule applies.
	HasMinimum bool
	Minimum    float64
	HasMaximum bool
	Maximum    float64
}

// APIOAuth describes a vendor's Connect (OAuth) flows. Flows with no
// AuthModeField means Connect is the vendor's only way to sign in.
type APIOAuth struct {
	AuthModeField   string
	AuthModeDefault string
	// Flows has one entry per auth mode that signs in through Connect; a
	// vendor without AuthModeField has one, with an empty AuthModeValue.
	Flows []APIOAuthFlow
	// HostField names the config field the grant is authorized for (the
	// Zendesk subdomain), HostScopeField the field that qualifies it (the
	// SharePoint cloud): changing either needs a new grant.
	HostField      string
	HostScopeField string
}

// APIOAuthFlow is one Connect flow: the auth mode it signs in and the CLI
// command that starts it, with the options it needs. A BrowserPicker flow
// has no command: after consent the user picks files in a browser picker
// (Google Sheets), which only the Streamkap UI runs.
type APIOAuthFlow struct {
	AuthModeValue  string
	ConnectCommand string
	BrowserPicker  bool
}

// Metric represents a metrics definition (primarily for sources).
type Metric struct {
	Attribute             string   `json:"attribute"`
	Context               string   `json:"context,omitempty"`
	Category              string   `json:"category,omitempty"`
	TimeSeriesAggregation string   `json:"time_series_aggregation,omitempty"`
	AllTimeAggregation    string   `json:"all_time_aggregation,omitempty"`
	PartAggregation       string   `json:"part_aggregation,omitempty"`
	InitialValue          any      `json:"initial_value,omitempty"`
	ValueColumn           string   `json:"value_column,omitempty"`
	InitialLabels         []string `json:"initial_labels,omitempty"`
	ClickhouseMetricName  string   `json:"clickhouse_metric_name,omitempty"`
}

// ConfigEntry represents a single configuration entry in the config array.
type ConfigEntry struct {
	Name                 string      `json:"name"`
	Description          string      `json:"description,omitempty"`
	UserDefined          bool        `json:"user_defined"`
	Required             *bool       `json:"required,omitempty"`
	OrderOfDisplay       *int        `json:"order_of_display,omitempty"`
	DisplayName          string      `json:"display_name,omitempty"`
	Value                ValueObject `json:"value"`
	Tab                  string      `json:"tab,omitempty"`
	KafkaConfig          any         `json:"kafka_config,omitempty"` // Can be bool or object
	Encrypt              bool        `json:"encrypt,omitempty"`
	DisplayAdvanced      bool        `json:"display_advanced,omitempty"`
	Conditions           []Condition `json:"conditions,omitempty"`
	SchemaLevel          string      `json:"schema_level,omitempty"`
	SchemaNameFormat     string      `json:"schema_name_format,omitempty"`
	SSHUpdateDeterminant bool        `json:"ssh_update_determinant,omitempty"`
	ShowLast             *int        `json:"show_last,omitempty"`
	NotClonable          bool        `json:"not_clonable,omitempty"`
	Global               bool        `json:"global,omitempty"`
	SetOnce              bool        `json:"set_once,omitempty"`
	IsOverwrite          bool        `json:"is_overwrite,omitempty"`
	IsDeleted            bool        `json:"is_deleted,omitempty"`
	APIFormShow          bool        `json:"-"`
	APIFormMinItems      int         `json:"-"`
}

// ValueObject represents the value field in a config entry.
type ValueObject struct {
	Control        string   `json:"control,omitempty"`
	Type           string   `json:"type,omitempty"`            // "raw" or "dynamic"
	Default        any      `json:"default,omitempty"`         // Can be string, int, bool, etc.
	RawValue       any      `json:"raw_value,omitempty"`       // Static value when type=raw, user_defined=false
	RawValues      []any    `json:"raw_values,omitempty"`      // Options for select controls (can be strings or bools)
	FunctionName   string   `json:"function_name,omitempty"`   // Dynamic resolution function
	DeriveFunction string   `json:"derive_function,omitempty"` // Derives a user-defined value after input resolution
	Dependencies   []string `json:"dependencies,omitempty"`    // Dependencies for dynamic resolution
	Max            *float64 `json:"max,omitempty"`             // Slider: maximum value
	Min            *float64 `json:"min,omitempty"`             // Slider: minimum value
	Step           *float64 `json:"step,omitempty"`            // Slider: step increment
	Rows           *int     `json:"rows,omitempty"`            // Textarea: display rows
	Placeholder    string   `json:"placeholder,omitempty"`     // Input placeholder text
	Readonly       bool     `json:"readonly,omitempty"`        // Read-only field
	Multiline      bool     `json:"multiline,omitempty"`       // Textarea: allow multiline input
	EarlyResolved  string   `json:"early_resolved,omitempty"`  // Early resolution function
	Validation     any      `json:"validation,omitempty"`      // Custom validation rules (flexible type)
}

// Condition represents conditional visibility based on other field values.
type Condition struct {
	Operator string `json:"operator"` // "EQ", "NE", "IN"
	Config   string `json:"config"`   // The config field to check
	Value    any    `json:"value"`    // The value to compare against
}

// TerraformType represents the Terraform type for a config entry.
type TerraformType string

const (
	TerraformTypeString TerraformType = "types.String"
	TerraformTypeInt64  TerraformType = "types.Int64"
	TerraformTypeBool   TerraformType = "types.Bool"
	TerraformTypeList   TerraformType = "types.List[types.String]"
	TerraformTypeJSON   TerraformType = "jsontypes.Normalized"
)

// ParseConnectorConfig reads and parses a configuration.latest.json file.
func ParseConnectorConfig(path string) (*ConnectorConfig, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("failed to read config file %s: %w", path, err)
	}

	var config ConnectorConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse config file %s: %w", path, err)
	}

	return &config, nil
}

// IsUserDefined returns true if this config entry should become a Terraform attribute.
// Only fields with user_defined=true should be exposed in the Terraform schema.
func (e *ConfigEntry) IsUserDefined() bool {
	return e.UserDefined
}

// IsSensitive returns true if this config entry should be marked as sensitive in Terraform.
// Fields with encrypt=true or control=password are considered sensitive.
func (e *ConfigEntry) IsSensitive() bool {
	return e.Encrypt || e.Value.Control == "password"
}

// IsRequired returns true if this config entry is required.
func (e *ConfigEntry) IsRequired() bool {
	if e.Required != nil {
		return *e.Required
	}
	return false
}

// IsSetOnce returns true if this config entry can only be set on resource creation.
// Such fields should use RequiresReplace() plan modifier in Terraform.
func (e *ConfigEntry) IsSetOnce() bool {
	return e.SetOnce
}

// IsReadOnly returns true if this config entry is read-only.
func (e *ConfigEntry) IsReadOnly() bool {
	return e.Value.Readonly
}

// IsBackendDerived reports whether the backend recalculates a readonly value
// from other configuration. These fields must not preserve stale prior state.
func (e *ConfigEntry) IsBackendDerived() bool {
	return e.IsReadOnly() && e.Value.DeriveFunction != ""
}

// IsDynamic returns true if this config entry's value is dynamically computed by the backend.
func (e *ConfigEntry) IsDynamic() bool {
	return e.Value.Type == "dynamic"
}

// IsConditional returns true if this config entry has conditional visibility.
func (e *ConfigEntry) IsConditional() bool {
	return len(e.Conditions) > 0
}

// HasDefault returns true if this config entry has a default value.
func (e *ConfigEntry) HasDefault() bool {
	return e.Value.Default != nil
}

// HasPlaceholderDefault returns true if the default value is a placeholder
// string like "<SSH.PUBLIC.KEY>" or "<API_KEY>" that the backend resolves
// to a real value server-side. These must not be emitted as Terraform
// `Default` — the placeholder would appear in the plan but the server
// returns the resolved value, causing "provider produced inconsistent
// result after apply" errors (GitHub issue #72).
func (e *ConfigEntry) HasPlaceholderDefault() bool {
	if !e.HasDefault() {
		return false
	}
	s, ok := e.Value.Default.(string)
	if !ok {
		return false
	}
	return len(s) >= 2 && s[0] == '<' && s[len(s)-1] == '>'
}

// GetDefault returns the default value for this config entry.
// Returns nil if no default is set.
func (e *ConfigEntry) GetDefault() any {
	return e.Value.Default
}

// GetDefaultString returns the default value as a string, or empty string if not set.
func (e *ConfigEntry) GetDefaultString() string {
	if e.Value.Default == nil {
		return ""
	}
	switch v := e.Value.Default.(type) {
	case string:
		return v
	case float64:
		// JSON numbers are decoded as float64
		if v == float64(int64(v)) {
			return fmt.Sprintf("%d", int64(v))
		}
		return fmt.Sprintf("%v", v)
	case bool:
		return fmt.Sprintf("%t", v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// GetDefaultInt64 returns the default value as int64, or 0 if not set or not a number.
// The backend stores number/slider-control defaults as strings (e.g. "180000"), so the
// string case is parsed rather than treated as unset — otherwise such fields would emit
// a bogus StaticInt64(0) default.
func (e *ConfigEntry) GetDefaultInt64() int64 {
	if e.Value.Default == nil {
		return 0
	}
	switch v := e.Value.Default.(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case string:
		if val, err := strconv.ParseInt(v, 10, 64); err == nil {
			return val
		}
		return 0
	default:
		return 0
	}
}

// Int64DefaultIsUnparseableString reports whether the default is a non-empty
// string that does not parse as an int64. Such a default silently collapses to
// 0 via GetDefaultInt64, so callers emitting an Int64 default should surface it
// rather than ship a wrong 0 (the class of bug behind the poll.timeout.ms
// regression).
func (e *ConfigEntry) Int64DefaultIsUnparseableString() bool {
	s, ok := e.Value.Default.(string)
	if !ok || s == "" {
		return false
	}
	_, err := strconv.ParseInt(s, 10, 64)
	return err != nil
}

// GetDefaultBool returns the default value as bool, or false if not set or not a boolean.
// As with number defaults, the backend stores some toggle defaults as strings
// (e.g. "true"), so the string case is parsed rather than treated as unset —
// otherwise such fields would emit a bogus StaticBool(false) default.
func (e *ConfigEntry) GetDefaultBool() bool {
	if e.Value.Default == nil {
		return false
	}
	switch v := e.Value.Default.(type) {
	case bool:
		return v
	case string:
		if val, err := strconv.ParseBool(v); err == nil {
			return val
		}
		return false
	default:
		return false
	}
}

// BoolDefaultIsUnparseableString reports whether the default is a non-empty
// string that does not parse as a bool. Such a default silently collapses to
// false via GetDefaultBool, so callers emitting a Bool default should surface it
// rather than ship a wrong false.
func (e *ConfigEntry) BoolDefaultIsUnparseableString() bool {
	s, ok := e.Value.Default.(string)
	if !ok || s == "" {
		return false
	}
	_, err := strconv.ParseBool(s)
	return err != nil
}

// TerraformType returns the appropriate Terraform type for this config entry.
// Callers must validate HasSupportedControl before using the returned type.
func (e *ConfigEntry) TerraformType() TerraformType {
	switch e.Value.Control {
	case "string", "password", "textarea", "datetime", "code-editor":
		return TerraformTypeString
	case "json":
		return TerraformTypeJSON
	case "number":
		// Number is often stored as string in the API, but we use Int64 for type safety
		return TerraformTypeInt64
	case "boolean", "toggle":
		return TerraformTypeBool
	case "one-select":
		return TerraformTypeString
	case "multi-select":
		return TerraformTypeList
	case "slider":
		return TerraformTypeInt64
	case "input":
		if e.Value.Type == "number" {
			return TerraformTypeInt64
		}
		return TerraformTypeString
	default:
		// Generation rejects unsupported controls through HasSupportedControl.
		return TerraformTypeString
	}
}

// HasSupportedControl reports whether TerraformType has an intentional mapping
// for the backend control. Unknown controls must stop generation instead of
// silently becoming string attributes with potentially incompatible values.
func (e *ConfigEntry) HasSupportedControl() bool {
	if e.Value.Control == "input" {
		return e.Value.Type == "number"
	}
	switch e.Value.Control {
	case "string", "password", "textarea", "datetime", "code-editor", "json",
		"number", "boolean", "toggle", "one-select", "multi-select", "slider":
		return true
	default:
		return false
	}
}

// TerraformAttributeName converts the backend config name to a Terraform-friendly attribute name.
// - Replaces "." with "_"
// - Replaces "-" with "_" (hyphens not allowed in TF attribute names)
// - Removes ".user.defined" suffix
// - Converts to snake_case
func (e *ConfigEntry) TerraformAttributeName() string {
	name := e.Name

	// Remove common suffixes that indicate user-facing fields
	name = strings.TrimSuffix(name, ".user.defined")
	name = strings.TrimSuffix(name, ".user.displayed")

	// Replace dots and hyphens with underscores
	name = strings.ReplaceAll(name, ".", "_")
	name = strings.ReplaceAll(name, "-", "_")

	// Convert camelCase to snake_case
	name = camelToSnake(name)

	return strings.ToLower(name)
}

// camelToSnake converts a camelCase or PascalCase string to snake_case.
// It also handles strings that already contain underscores.
func camelToSnake(s string) string {
	var result strings.Builder
	for i, r := range s {
		// If it's uppercase and not the first character
		if r >= 'A' && r <= 'Z' {
			// Check if we need to insert underscore
			if i > 0 {
				prev := rune(s[i-1])
				// Don't add underscore if previous char is underscore or uppercase
				// (to handle sequences like "SSLMode" -> "ssl_mode" not "s_s_l_mode")
				if prev != '_' && (prev < 'A' || prev > 'Z') {
					result.WriteRune('_')
				} else if prev >= 'A' && prev <= 'Z' && i+1 < len(s) {
					// Check next char - if lowercase, we need underscore before current
					// e.g., "SSLMode" -> the 'M' needs underscore before it
					next := rune(s[i+1])
					if next >= 'a' && next <= 'z' {
						result.WriteRune('_')
					}
				}
			}
			result.WriteRune(r)
		} else {
			result.WriteRune(r)
		}
	}
	return result.String()
}

// GetRawValues returns the list of allowed values for one-select or multi-select controls.
// Converts any boolean or numeric values to their string representation. Backend may
// return either flat strings ("array") or {value, label} objects ({"value":"array",
// "label":"Native array"}); the latter is unwrapped to just the value.
func (e *ConfigEntry) GetRawValues() []string {
	result := make([]string, 0, len(e.Value.RawValues))
	for _, v := range e.Value.RawValues {
		switch val := v.(type) {
		case string:
			result = append(result, strings.TrimSpace(val))
		case bool:
			result = append(result, fmt.Sprintf("%t", val))
		case float64:
			if val == float64(int64(val)) {
				result = append(result, fmt.Sprintf("%d", int64(val)))
			} else {
				result = append(result, fmt.Sprintf("%v", val))
			}
		case map[string]any:
			inner, ok := val["value"]
			if !ok {
				// Loud fail rather than silent `fmt.Sprintf("%v", map)` fallback.
				// That fallback is what emitted "map[label:... value:...]" into
				// OneOf validators in the first place. If a future backend
				// change drops `value`, we want to catch it early.
				panic(fmt.Sprintf("raw_values entry is a map but lacks a `value` key: %v — backend schema contract broken", v))
			}
			switch iv := inner.(type) {
			case string:
				result = append(result, strings.TrimSpace(iv))
			case bool:
				result = append(result, fmt.Sprintf("%t", iv))
			case float64:
				if iv == float64(int64(iv)) {
					result = append(result, fmt.Sprintf("%d", int64(iv)))
				} else {
					result = append(result, fmt.Sprintf("%v", iv))
				}
			default:
				// Same reasoning as the outer panic: silently emitting %v
				// for nil/unsupported types would land junk strings back
				// inside OneOf validators. Fail loudly instead.
				panic(fmt.Sprintf("raw_values entry has unsupported `value` type %T: %v — backend schema contract broken", iv, iv))
			}
		default:
			result = append(result, fmt.Sprintf("%v", v))
		}
	}
	return result
}

// GetSliderMin returns the minimum value for a slider control, or 0 if not set.
func (e *ConfigEntry) GetSliderMin() int64 {
	if e.Value.Min != nil {
		return int64(*e.Value.Min)
	}
	return 0
}

// GetSliderMax returns the maximum value for a slider control, or 0 if not set.
func (e *ConfigEntry) GetSliderMax() int64 {
	if e.Value.Max != nil {
		return int64(*e.Value.Max)
	}
	return 0
}

// GetSliderStep returns the step increment for a slider control, or 1 if not set.
func (e *ConfigEntry) GetSliderStep() int64 {
	if e.Value.Step != nil {
		return int64(*e.Value.Step)
	}
	return 1
}

// UserDefinedEntries returns only the config entries that should become Terraform attributes.
// These are entries where user_defined=true.
func (c *ConnectorConfig) UserDefinedEntries() []ConfigEntry {
	var entries []ConfigEntry
	for _, entry := range c.Config {
		if entry.IsUserDefined() {
			entries = append(entries, entry)
		}
	}
	return entries
}

// GetEntryByName returns the config entry with the given name, or nil if not found.
func (c *ConnectorConfig) GetEntryByName(name string) *ConfigEntry {
	for i := range c.Config {
		if c.Config[i].Name == name {
			return &c.Config[i]
		}
	}
	return nil
}

// ConditionOperator returns a human-readable description of the condition operator.
func (cond *Condition) ConditionOperator() string {
	switch cond.Operator {
	case "EQ":
		return "equals"
	case "NE":
		return "not equals"
	case "IN":
		return "in"
	default:
		return cond.Operator
	}
}

// GetConditionValueString returns the condition value as a string.
func (cond *Condition) GetConditionValueString() string {
	if cond.Value == nil {
		return ""
	}
	switch v := cond.Value.(type) {
	case string:
		return v
	case float64:
		if v == float64(int64(v)) {
			return fmt.Sprintf("%d", int64(v))
		}
		return fmt.Sprintf("%v", v)
	case bool:
		return fmt.Sprintf("%t", v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// GetConditionValueBool returns the condition value as a bool, or false if not a bool.
func (cond *Condition) GetConditionValueBool() bool {
	if v, ok := cond.Value.(bool); ok {
		return v
	}
	return false
}
