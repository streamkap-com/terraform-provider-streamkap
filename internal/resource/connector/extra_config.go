package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"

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
// unknown value.
func decodeExtraConfig(value jsontypes.Normalized) (map[string]any, error) {
	if value.IsNull() || value.IsUnknown() {
		return nil, nil
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(value.ValueString()), &settings); err != nil || settings == nil {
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
	var diags diag.Diagnostics
	if _, has := r.config.GetSchema().Attributes[extraConfigAttr]; !has {
		return diags
	}
	var prior jsontypes.Normalized
	diags.Append(state.GetAttribute(ctx, path.Root(extraConfigAttr), &prior)...)
	// Prior state passed the JSON-object check when it was planned.
	dropped, _ := decodeExtraConfig(prior)
	for key := range dropped {
		if _, set := configMap[key]; !set {
			configMap[key] = nil
		}
	}
	return diags
}

// refreshExtraConfig reads back only the settings the user configured: the
// API also returns every setting it derives, and those are not the user's. A
// setting the API does not echo (a secret, or one it cleared to a default)
// keeps its configured value, as typed secrets do.
func refreshExtraConfig(prior jsontypes.Normalized, response map[string]any) jsontypes.Normalized {
	settings, err := decodeExtraConfig(prior)
	if err != nil || settings == nil {
		return prior
	}
	changed := false
	for key, configured := range settings {
		echoed, ok := response[key]
		if !ok || echoed == nil || configured == nil || reflect.DeepEqual(configured, echoed) {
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
// read, the plan goes on and the save decides.
func (r *BaseConnectorResource) validateExtraConfig(ctx context.Context, model any) diag.Diagnostics {
	var diags diag.Diagnostics
	attribute := path.Root(extraConfigAttr)
	settings, err := decodeExtraConfig(extraConfigOf(model))
	if err != nil {
		diags.AddAttributeError(attribute, "Invalid extra_config", err.Error())
		return diags
	}
	if len(settings) == 0 {
		return diags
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
		return diags
	}
	diags.Append(r.checkServiceAccepts(ctx, keys)...)
	return diags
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
func (r *BaseConnectorResource) checkServiceAccepts(ctx context.Context, keys []string) diag.Diagnostics {
	var diags diag.Diagnostics
	attribute := path.Root(extraConfigAttr)
	entity, code := "sources", r.config.GetConnectorCode()
	if r.config.GetConnectorType() == ConnectorTypeDestination {
		entity = "destinations"
	}
	accepted, err := r.client.ConnectorSettings(ctx, entity, code)
	if err != nil {
		diags.AddAttributeWarning(attribute, "extra_config keys were not checked",
			fmt.Sprintf("Could not read the settings your Streamkap service accepts for this connector: %s. The API checks the keys when the resource is saved.", err))
		return diags
	}
	if accepted == nil {
		return diags
	}
	for _, key := range keys {
		if userSet, known := accepted[key]; !known {
			diags.AddAttributeError(attribute, "Unknown extra_config key",
				fmt.Sprintf("%q is not a setting your Streamkap service accepts for the %s connector. The API lists them: GET /%s/connectors?connector_code=%s.", key, code, entity, code))
		} else if !userSet {
			diags.AddAttributeError(attribute, "extra_config key is not configurable",
				fmt.Sprintf("%q is a setting Streamkap derives for the %s connector; it cannot be set.", key, code))
		}
	}
	return diags
}
