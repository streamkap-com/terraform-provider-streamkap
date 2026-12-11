package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"

	"github.com/streamkap-com/terraform-provider-streamkap/internal/api"
	"github.com/streamkap-com/terraform-provider-streamkap/internal/resource/shared"
)

// extraConfigAttr carries settings the service accepts but no typed attribute
// declares: the typed attributes are generated from the default connector
// mapping, and a service can run on a mapping that has more.
const extraConfigAttr = "extra_config"

// extraConfigOf returns the model's extra_config, null when the resource has
// none (API sources).
func extraConfigOf(model any) jsontypes.Normalized {
	if value, ok := shared.CaptureFields(model, []string{extraConfigAttr})[extraConfigAttr].(jsontypes.Normalized); ok {
		return value
	}
	return jsontypes.NewNormalizedNull()
}

// decodeExtraConfig returns the configured settings; nil for a null or
// unknown value. Numbers stay json.Number, so an integer past 2^53 reaches the
// API as written instead of rounded through float64.
func decodeExtraConfig(value jsontypes.Normalized) (map[string]any, error) {
	if value.IsNull() || value.IsUnknown() {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(value.ValueString()))
	decoder.UseNumber()
	var settings map[string]any
	if err := decoder.Decode(&settings); err != nil || settings == nil || decoder.More() {
		return nil, errors.New(`extra_config must be a JSON object, such as jsonencode({ "setting.name" = "value" })`)
	}
	return settings, nil
}

// addExtraConfig puts the model's extra settings into the request. The plan
// already refuses a key a typed attribute owns, but only for a value known at
// plan time; one computed from another resource is first seen here, and
// letting it through would overwrite the attribute's value in the save.
func (r *BaseConnectorResource) addExtraConfig(configMap map[string]any, model any) error {
	extra, err := decodeExtraConfig(extraConfigOf(model))
	if err != nil || len(extra) == 0 {
		return err
	}
	owners := r.attributeByAPIField()
	for _, key := range sortedKeys(extra) {
		if owner, typed := owners[key]; typed {
			return fmt.Errorf("extra_config key %q is set by the %q attribute: set that attribute and remove the key from extra_config", key, owner)
		}
		configMap[key] = extra[key]
	}
	return nil
}

func sortedKeys(settings map[string]any) []string {
	keys := make([]string, 0, len(settings))
	for key := range settings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// extraConfigStrings returns every string in an extra_config value. The
// attribute is Sensitive as a whole, and a setting's name need not say it is a
// credential, so each one is named as a sent secret for errors and debug logs.
func extraConfigStrings(value jsontypes.Normalized) []string {
	settings, _ := decodeExtraConfig(value)
	var found []string
	var walk func(v any)
	walk = func(v any) {
		switch typed := v.(type) {
		case string:
			found = append(found, typed)
		case map[string]any:
			for _, inner := range typed {
				walk(inner)
			}
		case []any:
			for _, inner := range typed {
				walk(inner)
			}
		}
	}
	walk(map[string]any(settings))
	return found
}

// clearDroppedExtraConfig sends null for each extra setting the prior state
// had and the plan dropped: the API keeps a key the request omits, so omitting
// it would leave the setting in place. configMap already holds the planned
// extra settings and every typed attribute's key, so a key found there is
// still set, by extra_config or by an attribute that has taken it over.
func (r *BaseConnectorResource) clearDroppedExtraConfig(ctx context.Context, configMap map[string]any, state tfsdk.State) diag.Diagnostics {
	prior, diags := r.stateExtraConfig(ctx, state)
	// Prior state passed the JSON-object check when it was planned.
	dropped, _ := decodeExtraConfig(prior)
	for key := range dropped {
		if _, set := configMap[key]; !set {
			configMap[key] = nil
		}
	}
	return diags
}

// stateExtraConfig returns extra_config from state: null when the resource has
// none (API sources) or is being created.
func (r *BaseConnectorResource) stateExtraConfig(ctx context.Context, state tfsdk.State) (jsontypes.Normalized, diag.Diagnostics) {
	prior := jsontypes.NewNormalizedNull()
	var diags diag.Diagnostics
	if _, has := r.config.GetSchema().Attributes[extraConfigAttr]; has && !state.Raw.IsNull() {
		diags.Append(state.GetAttribute(ctx, path.Root(extraConfigAttr), &prior)...)
	}
	return prior, diags
}

// refreshExtraConfig reads back only the settings the user configured: the
// API also returns every setting it derives, and those are not the user's. A
// setting the API does not echo (a secret) keeps its configured value, as
// typed secrets do; so does one the API stores in another form, which would
// otherwise differ from the configuration on every plan.
func refreshExtraConfig(prior jsontypes.Normalized, response map[string]any) jsontypes.Normalized {
	settings, err := decodeExtraConfig(prior)
	if err != nil || settings == nil {
		return prior
	}
	// Compared as the response is decoded (numbers as float64); settings keeps
	// the configured numbers exact for the keys that are written back as they are.
	var comparable map[string]any
	if json.Unmarshal([]byte(prior.ValueString()), &comparable) != nil {
		return prior
	}
	changed := false
	for key, configured := range comparable {
		echoed, ok := response[key]
		if !ok || echoed == nil || configured == nil || sameSetting(configured, echoed) {
			continue
		}
		settings[key] = echoed
		changed = true
	}
	if !changed {
		return prior
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		return prior
	}
	return jsontypes.NewNormalizedValue(string(encoded))
}

// sameSetting reports whether the API's echo is the configured value in the
// form the API stores it: an empty string is stored as the setting's default,
// and a number or boolean can come back as its string.
func sameSetting(configured, echoed any) bool {
	if configured == "" || reflect.DeepEqual(configured, echoed) {
		return true
	}
	switch configured.(type) {
	case string, float64, bool, json.Number:
		switch echoed.(type) {
		case string, float64, bool, json.Number:
			return fmt.Sprint(configured) == fmt.Sprint(echoed)
		}
	}
	return false
}

// setExtraConfig writes value into the model's extra_config field, if it has one.
func setExtraConfig(model any, value jsontypes.Normalized) {
	v, fields := shared.BuildTfsdkFieldIndex(model)
	if fieldPath, ok := fields[extraConfigAttr]; ok {
		if field := v.FieldByIndex(fieldPath); field.CanSet() && field.Type() == reflect.TypeOf(value) {
			field.Set(reflect.ValueOf(value))
		}
	}
}

// validateExtraConfig fails the plan for a key a typed attribute owns or the
// service does not accept, so a typo is not saved as a setting that does
// nothing. The API stays the authority: when the service's settings cannot be
// read, the plan goes on and the save decides. On an update it also reports
// whether the change needs a new connector: a set_once setting keeps the value
// it was created with, as its typed attribute's RequiresReplace says.
func (r *BaseConnectorResource) validateExtraConfig(ctx context.Context, model any, state tfsdk.State) (diags diag.Diagnostics, replace bool) {
	attribute := path.Root(extraConfigAttr)
	planned := extraConfigOf(model)
	settings, err := decodeExtraConfig(planned)
	if err != nil {
		diags.AddAttributeError(attribute, "Invalid extra_config", err.Error())
		return diags, false
	}
	prior, priorDiags := r.stateExtraConfig(ctx, state)
	diags.Append(priorDiags...)
	updating := !state.Raw.IsNull()
	// Prior state passed the JSON-object check when it was planned.
	priorSettings, _ := decodeExtraConfig(prior)
	if len(settings) == 0 && len(priorSettings) == 0 && !(updating && planned.IsUnknown()) {
		return diags, false
	}
	keys := sortedKeys(settings)
	owners := r.attributeByAPIField()
	for _, key := range keys {
		if owner, typed := owners[key]; typed {
			diags.AddAttributeError(attribute, "extra_config key has its own attribute",
				fmt.Sprintf("%q is set by the %q attribute. Set that attribute and remove the key from extra_config.", key, owner))
		}
	}
	if diags.HasError() || r.client == nil {
		return diags, false
	}
	accepted, acceptDiags := r.checkServiceAccepts(ctx, keys)
	diags.Append(acceptDiags...)
	if !updating || accepted == nil {
		return diags, false
	}
	if planned.IsUnknown() {
		// Known only at apply, so it may change any set_once setting it can carry.
		for key, setting := range accepted {
			if _, typed := owners[key]; setting.SetOnce && setting.UserDefined && !typed {
				return diags, true
			}
		}
		return diags, false
	}
	var changed []string
	for key, setting := range accepted {
		if setting.SetOnce && settingChanged(priorSettings, settings, key) {
			changed = append(changed, fmt.Sprintf("%q", key))
		}
	}
	if len(changed) == 0 {
		return diags, false
	}
	sort.Strings(changed)
	// The plan cannot show which key forces the replacement: the value is sensitive.
	diags.AddAttributeWarning(attribute, "extra_config change replaces the connector",
		fmt.Sprintf("%s can only be set when the connector is created, so changing, adding or removing it replaces the connector.", strings.Join(changed, ", ")))
	return diags, true
}

// settingChanged reports whether key differs between two extra_config values,
// counting a value in the form the API stores it (true as "true") as the same.
func settingChanged(before, after map[string]any, key string) bool {
	was, had := before[key]
	is, has := after[key]
	if had != has {
		return true
	}
	return !reflect.DeepEqual(was, is) && (is == "" || !sameSetting(is, was))
}

// attributeByAPIField names the attribute that sets each API field. Several
// can share one (deprecated aliases); the current one wins.
func (r *BaseConnectorResource) attributeByAPIField() map[string]string {
	attributes := r.config.GetSchema().Attributes
	current := func(name string) bool {
		attribute, ok := attributes[name]
		return ok && attribute.GetDeprecationMessage() == ""
	}
	owners := map[string]string{}
	for name, apiField := range r.config.GetFieldMappings() {
		owner, taken := owners[apiField]
		if !taken || (current(name) && !current(owner)) || (current(name) == current(owner) && name < owner) {
			owners[apiField] = name
		}
	}
	return owners
}

// checkServiceAccepts compares keys with the settings the caller's service
// accepts for this connector.
func (r *BaseConnectorResource) checkServiceAccepts(ctx context.Context, keys []string) (map[string]api.ConnectorSetting, diag.Diagnostics) {
	var diags diag.Diagnostics
	attribute := path.Root(extraConfigAttr)
	entity, code := "sources", r.config.GetConnectorCode()
	if r.config.GetConnectorType() == ConnectorTypeDestination {
		entity = "destinations"
	}
	accepted, err := r.client.ConnectorSettings(ctx, entity, code)
	if err != nil {
		diags.AddAttributeWarning(attribute, "extra_config keys were not checked",
			fmt.Sprintf("Could not read the settings your Streamkap service accepts for this connector: %s. A key your service does not accept may be ignored when the resource is saved, and a change to a setting that can only be set at create is not planned as a replacement.", err))
		return nil, diags
	}
	if accepted == nil {
		diags.AddAttributeWarning(attribute, "extra_config keys were not checked",
			fmt.Sprintf("Your Streamkap service does not list the %s connector (GET /%s/connectors?connector_code=%s), so its extra_config keys could not be checked. A key it does not accept may be ignored when the resource is saved.", code, entity, code))
		return nil, diags
	}
	for _, key := range keys {
		if setting, known := accepted[key]; !known {
			diags.AddAttributeError(attribute, "Unknown extra_config key",
				fmt.Sprintf("%q is not a setting your Streamkap service accepts for the %s connector. The API lists them: GET /%s/connectors?connector_code=%s.", key, code, entity, code))
		} else if !setting.UserDefined {
			diags.AddAttributeError(attribute, "extra_config key is not configurable",
				fmt.Sprintf("%q is a setting Streamkap derives for the %s connector; it cannot be set.", key, code))
		}
	}
	return accepted, diags
}
