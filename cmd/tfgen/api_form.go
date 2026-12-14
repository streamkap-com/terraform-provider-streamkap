package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type apiFormProperty struct {
	Type     string   `json:"type"`
	Default  any      `json:"default"`
	Enum     []any    `json:"enum"`
	MinItems int      `json:"minItems"`
	Minimum  *float64 `json:"minimum"`
	Maximum  *float64 `json:"maximum"`
	Items    struct {
		Enum []any `json:"enum"`
	} `json:"items"`
}

type apiFormOAuthFlow struct {
	AuthMode     *string `json:"auth_mode"`
	Environments []struct {
		Key string `json:"key"`
	} `json:"environments"`
	ClientFields   []string `json:"client_fields"`
	HostField      string   `json:"host_field"`
	HostScopeField string   `json:"host_scope_field"`
	// Picker is set on a flow whose grant then opens a file picker in the
	// browser; its keys are deployment values, so only its presence matters.
	Picker json.RawMessage `json:"picker"`
}

type apiFormContract struct {
	OAuthFlows []apiFormOAuthFlow `json:"oauth_flows"`
	JSONSchema struct {
		Required          []string                     `json:"required"`
		Properties        map[string]apiFormProperty   `json:"properties"`
		DependentRequired map[string][]string          `json:"dependentRequired"`
		AllOf             []map[string]json.RawMessage `json:"allOf"`
	} `json:"json_schema"`
	UISchema apiFormControl `json:"ui_schema"`
}

type apiFormRule struct {
	Effect    string `json:"effect"`
	Condition struct {
		Scope string `json:"scope"`
		// Schema is {"const": v}, {"enum": [...]} or {} (always true). A map
		// keeps a present `"const": false` distinct from an absent const.
		Schema map[string]any `json:"schema"`
	} `json:"condition"`
}

type apiFormControl struct {
	Type     string           `json:"type"`
	Scope    string           `json:"scope"`
	Elements []apiFormControl `json:"elements"`
	Rule     *apiFormRule     `json:"rule"`
}

// rules maps each field to the rule on its control. A rule on a layout would
// apply to every control inside it and a second rule on one field would
// replace the first; neither is modelled, so both stop generation.
func (control apiFormControl) rules() (map[string]*apiFormRule, error) {
	rules := map[string]*apiFormRule{}
	var visit func(apiFormControl) error
	visit = func(item apiFormControl) error {
		if item.Rule != nil {
			if item.Type != "Control" {
				return fmt.Errorf("rule on a %q element is not supported; put it on each control", item.Type)
			}
			field := strings.TrimPrefix(item.Scope, "#/properties/")
			if _, ok := rules[field]; ok {
				return fmt.Errorf("field %q has more than one rule", field)
			}
			rules[field] = item.Rule
		}
		for _, child := range item.Elements {
			if err := visit(child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(control); err != nil {
		return nil, err
	}
	return rules, nil
}

// formValue renders a condition value the way the provider compares it at plan
// time: strings as they are, booleans as "true"/"false".
func formValue(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case bool:
		if v {
			return "true", true
		}
		return "false", true
	}
	return "", false
}

// propertyValues lists every value a condition property can take, so a HIDE
// rule can be inverted into the values that show the control.
func propertyValues(property apiFormProperty) []string {
	if property.Type == "boolean" {
		return []string{"true", "false"}
	}
	values := make([]string, 0, len(property.Enum))
	for _, item := range property.Enum {
		if value, ok := formValue(item); ok {
			values = append(values, value)
		}
	}
	return values
}

// visibility resolves a rule to its condition field and the values of it that
// show the control. hidden reports a control that no value shows.
func (form *apiFormContract) visibility(rule *apiFormRule) (conditionField string, showWhen []string, hidden bool, err error) {
	conditionField = strings.TrimPrefix(rule.Condition.Scope, "#/properties/")
	if conditionField == "" || conditionField == rule.Condition.Scope {
		return "", nil, false, fmt.Errorf("unsupported condition scope %q", rule.Condition.Scope)
	}
	var matched []string
	matchesAll := false
	switch {
	case len(rule.Condition.Schema) == 0:
		matchesAll = true
	case rule.Condition.Schema["const"] != nil:
		value, ok := formValue(rule.Condition.Schema["const"])
		if !ok {
			return "", nil, false, fmt.Errorf("unsupported condition const %v", rule.Condition.Schema["const"])
		}
		matched = []string{value}
	case rule.Condition.Schema["enum"] != nil:
		items, _ := rule.Condition.Schema["enum"].([]any)
		for _, item := range items {
			value, ok := formValue(item)
			if !ok {
				return "", nil, false, fmt.Errorf("unsupported condition enum value %v", item)
			}
			matched = append(matched, value)
		}
		if len(matched) == 0 {
			return "", nil, false, fmt.Errorf("unsupported condition enum %v", rule.Condition.Schema["enum"])
		}
	default:
		return "", nil, false, fmt.Errorf("unsupported condition schema %v", rule.Condition.Schema)
	}
	if rule.Effect != "SHOW" && rule.Effect != "HIDE" {
		return "", nil, false, fmt.Errorf("unsupported rule effect %q", rule.Effect)
	}
	if matchesAll {
		if rule.Effect == "SHOW" {
			return "", nil, false, nil
		}
		return conditionField, nil, true, nil
	}
	// A condition on a field the form does not declare has no attribute to
	// read at plan time, so the generated check would silently never apply.
	property, ok := form.JSONSchema.Properties[conditionField]
	if !ok {
		return "", nil, false, fmt.Errorf("no condition property %q", conditionField)
	}
	if rule.Effect == "SHOW" {
		return conditionField, matched, false, nil
	}
	values := propertyValues(property)
	if len(values) == 0 {
		return "", nil, false, fmt.Errorf("condition property %q lists no values to invert HIDE against", conditionField)
	}
	for _, value := range values {
		if !slices.Contains(matched, value) {
			showWhen = append(showWhen, value)
		}
	}
	return conditionField, showWhen, len(showWhen) == 0, nil
}

// oauthMode derives the vendor's Connect flows from the form's oauth_flows,
// each naming the auth_mode value it signs in; a flow without one belongs to a
// vendor that signs in only through Connect.
func (form *apiFormContract) oauthMode(code string) (APIOAuth, error) {
	if len(form.OAuthFlows) == 0 {
		return APIOAuth{}, nil
	}
	property, hasMode := form.JSONSchema.Properties[authModeProperty]
	oauth := APIOAuth{HostField: form.OAuthFlows[0].HostField, HostScopeField: form.OAuthFlows[0].HostScopeField}
	for _, field := range []string{oauth.HostField, oauth.HostScopeField} {
		// A missing host field would silently turn off the new-grant check on a host change.
		if _, ok := form.JSONSchema.Properties[field]; field != "" && !ok {
			return APIOAuth{}, fmt.Errorf("has an OAuth flow authorized for %q, which the form does not declare", field)
		}
	}
	several := len(form.OAuthFlows) > 1
	for _, flow := range form.OAuthFlows {
		mode := ""
		if flow.AuthMode != nil {
			mode = *flow.AuthMode
		}
		switch {
		case flow.HostField != oauth.HostField || flow.HostScopeField != oauth.HostScopeField:
			return APIOAuth{}, fmt.Errorf("has OAuth flows authorized for different host fields")
		case !hasMode && mode != "":
			return APIOAuth{}, fmt.Errorf("has an OAuth flow for auth_mode %q, but no auth_mode", mode)
		case hasMode && !slices.Contains(propertyValues(property), mode):
			return APIOAuth{}, fmt.Errorf("has an OAuth flow for auth_mode %q, which auth_mode does not offer", mode)
		case slices.ContainsFunc(oauth.Flows, func(seen APIOAuthFlow) bool { return seen.AuthModeValue == mode }):
			return APIOAuth{}, fmt.Errorf("has two OAuth flows for auth_mode %q", mode)
		}
		if len(flow.Picker) > 0 && string(flow.Picker) != "null" {
			oauth.Flows = append(oauth.Flows, APIOAuthFlow{AuthModeValue: mode, BrowserPicker: true})
			continue
		}
		oauth.Flows = append(oauth.Flows, APIOAuthFlow{AuthModeValue: mode, ConnectCommand: connectCommand(code, mode, several, flow)})
	}
	if hasMode {
		oauth.AuthModeField = authModeProperty
		oauth.AuthModeDefault, _ = formValue(property.Default)
	}
	return oauth, nil
}

// connectCommand is the CLI command that starts one Connect flow. A vendor
// with several flows names the one to start by its auth mode.
func connectCommand(code, mode string, several bool, flow apiFormOAuthFlow) string {
	command := "`streamkap sources start-source-oauth-connect " + code
	if several {
		command += " --auth-mode " + mode
	}
	switch {
	case flow.HostField != "" && flow.HostScopeField != "":
		command += " --environment <" + flow.HostScopeField + ">:<" + flow.HostField + ">"
	case flow.HostField != "":
		command += " --environment <" + flow.HostField + ">"
	case len(flow.Environments) > 1:
		keys := make([]string, 0, len(flow.Environments))
		for _, environment := range flow.Environments {
			keys = append(keys, environment.Key)
		}
		command += " --environment <" + strings.Join(keys, "|") + ">"
	}
	if len(flow.ClientFields) > 0 {
		return command + " --body <file>`, the file holding your OAuth client's " + strings.Join(flow.ClientFields, " and ") + " as JSON"
	}
	return command + "`"
}

// connectMode reports whether mode signs in through Connect.
func (oauth APIOAuth) connectMode(mode string) bool {
	return slices.ContainsFunc(oauth.Flows, func(flow APIOAuthFlow) bool { return flow.AuthModeValue == mode })
}

// requirementBranch is the then or else of an allOf rule: the fields it
// requires, and constraints on them while it applies.
type requirementBranch struct {
	Required   []string                       `json:"required"`
	Properties map[string]requirementBoundary `json:"properties"`
}

// requirementBoundary is what a branch may say about a field it requires: its
// type, which the attribute's own type already fixes; a minLength of 1, which
// the required check already enforces, since an empty string counts as unset;
// and bounds, which the plan checks. Any other keyword stops generation.
type requirementBoundary struct {
	Type      string   `json:"type"`
	MinLength *int     `json:"minLength"`
	Minimum   *float64 `json:"minimum"`
	Maximum   *float64 `json:"maximum"`
}

// requirements reads the json_schema allOf rules, each an if on one field
// with then and else branches that require fields. Both must be Terraform
// attributes, which the plan-time check reads. Any other shape stops
// generation rather than silently dropping a requirement.
func (form *apiFormContract) requirements(config *ConnectorConfig) ([]APIRequirement, error) {
	configurable := func(name string) bool {
		entry := config.GetEntryByName(name)
		return entry != nil && entry.UserDefined
	}
	var requirements []APIRequirement
	for i, rule := range form.JSONSchema.AllOf {
		for key := range rule {
			if key != "if" && key != "then" && key != "else" {
				return nil, fmt.Errorf("allOf[%d] has unsupported keyword %q", i, key)
			}
		}
		var condition struct {
			Properties map[string]map[string]any `json:"properties"`
			Required   []string                  `json:"required"`
		}
		if err := strictUnmarshal(rule["if"], &condition); err != nil || len(condition.Properties) != 1 {
			return nil, fmt.Errorf("allOf[%d]: an if must test exactly one property (%v)", i, err)
		}
		var field string
		var test map[string]any
		for name, values := range condition.Properties {
			field, test = name, values
		}
		if !configurable(field) {
			return nil, fmt.Errorf("allOf[%d] tests %q, which is not a configurable attribute", i, field)
		}
		if len(condition.Required) > 1 || (len(condition.Required) == 1 && condition.Required[0] != field) {
			return nil, fmt.Errorf("allOf[%d] on %q also requires %v in its if", i, field, condition.Required)
		}
		values, err := requirementValues(test)
		if err != nil {
			return nil, fmt.Errorf("allOf[%d] on %q: %w", i, field, err)
		}
		// An absent field passes an if that does not require it; the form
		// fills its default first.
		unsetHolds := len(condition.Required) == 0
		if property := form.JSONSchema.Properties[field]; property.Default != nil {
			defaults, err := defaultValues(property.Default)
			if err != nil {
				return nil, fmt.Errorf("allOf[%d] on %q: %w", i, field, err)
			}
			unsetHolds = slices.ContainsFunc(defaults, func(value string) bool { return slices.Contains(values, value) })
		}
		if len(rule["then"]) == 0 && len(rule["else"]) == 0 {
			return nil, fmt.Errorf("allOf[%d] on %q has neither then nor else", i, field)
		}
		for _, branch := range []string{"then", "else"} {
			if len(rule[branch]) == 0 {
				continue
			}
			var requires requirementBranch
			if err := strictUnmarshal(rule[branch], &requires); err != nil || len(requires.Required) == 0 {
				return nil, fmt.Errorf("allOf[%d] %s must only require fields (%v)", i, branch, err)
			}
			for name, boundary := range requires.Properties {
				if !slices.Contains(requires.Required, name) {
					return nil, fmt.Errorf("allOf[%d] %s constrains %q without requiring it", i, branch, name)
				}
				if (boundary.Minimum != nil || boundary.Maximum != nil) && config.GetEntryByName(name).TerraformType() != TerraformTypeInt64 {
					return nil, fmt.Errorf("allOf[%d] %s bounds %q, which is not a number", i, branch, name)
				}
				if boundary.MinLength != nil && *boundary.MinLength != 1 {
					return nil, fmt.Errorf("allOf[%d] %s sets minLength %d on %q; only 1 (not empty) is supported", i, branch, *boundary.MinLength, name)
				}
			}
			for _, name := range requires.Required {
				if !configurable(name) {
					return nil, fmt.Errorf("allOf[%d] %s requires %q, which is not a configurable attribute", i, branch, name)
				}
				requirement := APIRequirement{Field: name, ConditionField: field, ConditionValues: values,
					UnsetHolds: unsetHolds, Otherwise: branch == "else"}
				if boundary := requires.Properties[name]; boundary.Minimum != nil {
					requirement.HasMinimum, requirement.Minimum = true, *boundary.Minimum
				}
				if boundary := requires.Properties[name]; boundary.Maximum != nil {
					requirement.HasMaximum, requirement.Maximum = true, *boundary.Maximum
				}
				requirements = append(requirements, requirement)
			}
		}
	}
	return requirements, nil
}

// requirementValues reads an if test: {"const": v}, {"enum": [...]} or, on a
// list, {"contains": {"const": v}}.
func requirementValues(test map[string]any) ([]string, error) {
	if contains, ok := test["contains"].(map[string]any); ok && len(test) == 1 {
		test = contains
	}
	if len(test) != 1 {
		return nil, fmt.Errorf("unsupported test %v", test)
	}
	var items []any
	switch {
	case test["const"] != nil:
		items = []any{test["const"]}
	case test["enum"] != nil:
		items, _ = test["enum"].([]any)
	}
	values := make([]string, 0, len(items))
	for _, item := range items {
		value, ok := formValue(item)
		if !ok {
			return nil, fmt.Errorf("unsupported test value %v", item)
		}
		values = append(values, value)
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("unsupported test %v", test)
	}
	return values, nil
}

// defaultValues is a property's default as strings: a list's items, or the
// one scalar.
func defaultValues(value any) ([]string, error) {
	items, isList := value.([]any)
	if !isList {
		items = []any{value}
	}
	values := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := formValue(item)
		if !ok {
			return nil, fmt.Errorf("unsupported default %v", item)
		}
		values = append(values, text)
	}
	return values, nil
}

// strictUnmarshal decodes data into v, refusing keys v does not declare.
func strictUnmarshal(data json.RawMessage, v any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(v)
}

// authModeProperty is the form field that selects how an API source signs
// in: the backend names it the same for every vendor, and refuses a secret
// typed for a mode other than the selected one.
const authModeProperty = "auth_mode"

func applyAPIFormContract(config *ConnectorConfig, code, path string) error {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return fmt.Errorf("read API source form %s: %w", path, err)
	}
	var form apiFormContract
	if err := json.Unmarshal(data, &form); err != nil {
		return fmt.Errorf("parse API source form %s: %w", path, err)
	}
	if len(form.JSONSchema.Properties) == 0 {
		return fmt.Errorf("API source form %s has no json_schema.properties", path)
	}
	required := make(map[string]bool, len(form.JSONSchema.Required))
	for _, name := range form.JSONSchema.Required {
		required[name] = true
	}
	if _, ok := form.JSONSchema.Properties[authModeProperty]; ok {
		config.APIAuthModeField = authModeProperty
	}
	if config.APIOAuth, err = form.oauthMode(code); err != nil {
		return fmt.Errorf("API source form %s %w", path, err)
	}
	if oauth := config.APIOAuth; oauth.AuthModeField != "" && oauth.connectMode(oauth.AuthModeDefault) {
		// The artifacts describe a deployment that provisions Connect; one that
		// does not serves another default. Terraform must not depend on which.
		property := form.JSONSchema.Properties[oauth.AuthModeField]
		property.Default = nil
		form.JSONSchema.Properties[oauth.AuthModeField] = property
		required[oauth.AuthModeField] = true
		config.APIOAuth.AuthModeDefault = ""
	}
	for _, field := range slices.Sorted(maps.Keys(form.JSONSchema.DependentRequired)) {
		requires := form.JSONSchema.DependentRequired[field]
		for _, name := range append([]string{field}, requires...) {
			if _, ok := form.JSONSchema.Properties[name]; !ok {
				return fmt.Errorf("API source form %s: dependentRequired names unknown property %q", path, name)
			}
		}
		config.APIDependencies = append(config.APIDependencies, APIDependency{Field: field, Requires: requires})
	}
	rules, err := form.UISchema.rules()
	if err != nil {
		return fmt.Errorf("API source form %s: %w", path, err)
	}
	for i := range config.Config {
		entry := &config.Config[i]
		if !entry.UserDefined {
			continue
		}
		property, ok := form.JSONSchema.Properties[entry.Name]
		if !ok {
			return fmt.Errorf("API source form %s is missing property %q", path, entry.Name)
		}
		var conditionField string
		var showWhen []string
		if rule := rules[entry.Name]; rule != nil {
			var hidden bool
			if conditionField, showWhen, hidden, err = form.visibility(rule); err != nil {
				return fmt.Errorf("API source form %s has an unsupported rule for %q: %w", path, entry.Name, err)
			}
			if hidden {
				entry.UserDefined = false
				continue
			}
		}
		entry.APIFormShow = len(showWhen) > 0
		// The provider checks a secret against the selected mode only on the
		// auth mode field, the one the backend refuses other modes' secrets by.
		// A secret shown by another field would skip that check silently.
		if entry.APIFormShow && conditionField != authModeProperty && (entry.IsSensitive() || isSecretField(entry.TerraformAttributeName())) {
			return fmt.Errorf("API source form %s shows secret %q by %q, not by %q; the plan-time check for a secret of another sign-in mode reads only %q", path, entry.Name, conditionField, authModeProperty, authModeProperty)
		}
		needsInput := required[entry.Name] && !entry.APIFormShow
		if entry.APIFormShow {
			conditionDefault, _ := formValue(form.JSONSchema.Properties[conditionField].Default)
			config.APIConditions = append(config.APIConditions, APICondition{Field: entry.Name, ConditionField: conditionField, ConditionValues: showWhen, ConditionDefault: conditionDefault, Required: required[entry.Name]})
		}
		entry.Required = &needsInput
		entry.Value.Default = property.Default
		entry.APIFormMinItems = property.MinItems
		if entry.Value.Min == nil {
			entry.Value.Min = property.Minimum
		}
		if entry.Value.Max == nil {
			entry.Value.Max = property.Maximum
		}
		if entry.Value.Control == "multi-select" && len(property.Items.Enum) == 0 {
			entry.Value.RawValues = nil
		}
	}
	if config.APIRequirements, err = form.requirements(config); err != nil {
		return fmt.Errorf("API source form %s: %w", path, err)
	}
	if len(config.APIOAuth.Flows) > 0 {
		if config.GetEntryByName(oauthGrantField) != nil {
			return fmt.Errorf("API source form %s: backend config already declares %q", path, oauthGrantField)
		}
		config.Config = append(config.Config, oauthGrantEntry(config.DisplayName, code, config.APIOAuth))
	}
	return nil
}

const oauthGrantField = "oauth_grant_id"

const oauthGuideURL = "https://registry.terraform.io/providers/streamkap-com/streamkap/latest/docs/guides/oauth-grants"

// oauthGrantEntry is the create/update handoff for the Connect flow. The
// backend accepts it in config and swaps it for the credentials the flow
// stored; it is not a config-model field, so neither artifact declares it.
func oauthGrantEntry(displayName, code string, oauth APIOAuth) ConfigEntry {
	required := false
	var commands, pickers []string
	for _, flow := range oauth.Flows {
		switch {
		case flow.BrowserPicker:
			pickers = append(pickers, "With "+oauth.AuthModeField+" = \""+flow.AuthModeValue+"\", Connect opens a file picker that only the Streamkap UI runs: create the source there and import it. ")
		case len(oauth.Flows) > 1:
			commands = append(commands, flow.ConnectCommand+" for "+oauth.AuthModeField+" = \""+flow.AuthModeValue+"\"")
		default:
			commands = append(commands, flow.ConnectCommand)
		}
	}
	description := "Single-use grant from Connect with " + displayName + ", which Terraform cannot run. "
	if len(commands) > 0 {
		description += "Get one with the Streamkap CLI: run " + strings.Join(commands, " or ") + ", open the returned authorize_url and approve, then run `streamkap sources poll-source-oauth-grant " + code + " --state <state>` until it returns oauth_grant_id " +
			"(see the [OAuth grants guide](" + oauthGuideURL + ")). " +
			"Set the grant to create the source or to reconnect it within 10 minutes; saving the source spends it. "
	}
	description += strings.Join(pickers, "") +
		"To use Connect in the Streamkap UI instead, create the source there and import it, leaving this unset."
	return ConfigEntry{
		Name:        oauthGrantField,
		DisplayName: "OAuth grant ID",
		Description: description,
		UserDefined: true,
		Required:    &required,
		Encrypt:     true,
		Value:       ValueObject{Control: "password"},
		APIFormShow: true,
	}
}
