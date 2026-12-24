package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"reflect"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/streamkap-com/terraform-provider-streamkap/internal/api"
	"github.com/streamkap-com/terraform-provider-streamkap/internal/resource/shared"
)

// extraConfigAttr carries settings the service accepts but no typed attribute
// declares: the typed attributes are generated from the default connector
// mapping, and a service can run on a mapping that has more.
const extraConfigAttr = "extra_config"

// extraConfigOf returns the model's extra_config, null when the resource has
// none (API sources).
func extraConfigOf(model any) types.String {
	if value, ok := shared.CaptureFields(model, []string{extraConfigAttr})[extraConfigAttr].(types.String); ok {
		return value
	}
	return types.StringNull()
}

// decodeExtraConfig returns the configured settings; nil for a null or
// unknown value. Numbers stay json.Number, so an integer past 2^53 reaches the
// API as written instead of rounded through float64.
func decodeExtraConfig(value types.String) (map[string]any, error) {
	if value.IsNull() || value.IsUnknown() {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(value.ValueString()))
	decoder.UseNumber()
	var settings map[string]any
	if err := decoder.Decode(&settings); err != nil || settings == nil || decoder.Decode(new(any)) != io.EOF {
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
func extraConfigStrings(value types.String) []string {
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
func (r *BaseConnectorResource) stateExtraConfig(ctx context.Context, state tfsdk.State) (types.String, diag.Diagnostics) {
	prior := types.StringNull()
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
func refreshExtraConfig(prior types.String, response map[string]any) types.String {
	settings, err := decodeExtraConfig(prior)
	if err != nil || settings == nil {
		return prior
	}
	changed := false
	for key, configured := range settings {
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
	return types.StringValue(string(encoded))
}

// sameSetting reports whether the API's echo is the configured value in the
// form the API stores it: an empty string is stored as the setting's default,
// and a number or boolean can come back as its string, a boolean in any case.
func sameSetting(configured, echoed any) bool {
	if configured == "" || reflect.DeepEqual(configured, echoed) || reflect.DeepEqual(asEchoed(configured), echoed) {
		return true
	}
	_, configuredBool := configured.(bool)
	_, echoedBool := echoed.(bool)
	if configuredBool || echoedBool {
		return strings.EqualFold(fmt.Sprint(configured), fmt.Sprint(echoed))
	}
	_, configuredString := configured.(string)
	_, echoedString := echoed.(string)
	if configuredString && echoedString {
		return false
	}
	left, right := settingNumber(configured), settingNumber(echoed)
	return left != nil && right != nil && left.Cmp(right) == 0
}

// asEchoed decodes a configured value the way the client decodes the API's
// response, with numbers as float64, so a number the response rounded, or one
// inside a list or object, matches its echo.
func asEchoed(configured any) any {
	encoded, err := json.Marshal(configured)
	if err != nil {
		return configured
	}
	var decoded any
	if json.Unmarshal(encoded, &decoded) != nil {
		return configured
	}
	return decoded
}

// An equivalent decimal spelling must not replace a source after import.
// Comparing as float64 would also collapse distinct large integers.
func settingNumber(value any) *big.Rat {
	switch value.(type) {
	case string, float64, json.Number:
		s := fmt.Sprint(value)
		if json.Valid([]byte(s)) {
			n, _ := new(big.Rat).SetString(s)
			return n
		}
	}
	return nil
}

// setExtraConfig writes value into the model's extra_config field, if it has one.
func setExtraConfig(model any, value types.String) {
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
		replace = unknownExtraConfigReplaces(&diags, accepted, owners)
		return diags, replace
	}
	replace = r.setOnceChangeReplaces(ctx, &diags, state, accepted, owners, priorSettings, settings)
	return diags, replace
}

// unknownExtraConfigReplaces reports whether a value known only at apply needs
// a new connector: it may change any set_once setting it can carry.
func unknownExtraConfigReplaces(diags *diag.Diagnostics, accepted map[string]api.ConnectorSetting, owners map[string]string) bool {
	var carried []string
	for key, setting := range accepted {
		if _, typed := owners[key]; setting.SetOnce && setting.UserDefined && !typed {
			carried = append(carried, fmt.Sprintf("%q", key))
		}
	}
	if len(carried) == 0 {
		return false
	}
	sort.Strings(carried)
	diags.AddAttributeWarning(path.Root(extraConfigAttr), "extra_config change replaces the connector",
		fmt.Sprintf("extra_config is known only at apply, so the connector is replaced: the value may change %s, which can only be set when the connector is created.", strings.Join(carried, ", ")))
	return true
}

// setOnceChangeReplaces reports whether the planned extra_config changes a
// set_once setting, warning which keys force the replacement: the plan cannot
// show them, the value is sensitive.
func (r *BaseConnectorResource) setOnceChangeReplaces(ctx context.Context, diags *diag.Diagnostics, state tfsdk.State, accepted map[string]api.ConnectorSetting, owners map[string]string, prior, planned map[string]any) bool {
	changed, reset, unchecked, liveErr := r.changedSetOnceKeys(ctx, state, accepted, owners, prior, planned)
	attribute := path.Root(extraConfigAttr)
	if len(unchecked) > 0 {
		reason := "the API does not return it"
		if liveErr != nil {
			reason = liveErr.Error()
		}
		diags.AddAttributeWarning(attribute, "extra_config change not planned as a replacement",
			fmt.Sprintf("%s can only be set when the connector is created, and the connector's current value could not be read (%s), so this plan updates the connector in place. Check the current value before applying. If it differs, replace the resource.", strings.Join(unchecked, ", "), reason))
	}
	if len(reset) > 0 {
		diags.AddAttributeWarning(attribute, "extra_config null resets a setting",
			fmt.Sprintf("%s is null, and the connector has a value for it now. The save returns it to its default in place, though it can only be set when the connector is created. Check the current value before applying.", strings.Join(reset, ", ")))
	}
	if len(changed) == 0 {
		return false
	}
	diags.AddAttributeWarning(attribute, "extra_config change replaces the connector",
		fmt.Sprintf("%s can only be set when the connector is created, so changing, adding or removing it replaces the connector.", strings.Join(changed, ", ")))
	return true
}

// changedSetOnceKeys returns, quoted and sorted, the set_once keys the plan
// changes, those it adds as null while the connector has a value, and those it
// adds whose current value could not be read, with the read's error if it
// failed. A null returns the setting to its default, so it counts as absent;
// the live value may be that default, so an added null never replaces. A key
// its own attribute sets is left to that attribute's RequiresReplace: moving
// the value there must not replace the connector.
func (r *BaseConnectorResource) changedSetOnceKeys(ctx context.Context, state tfsdk.State, accepted map[string]api.ConnectorSetting, owners map[string]string, prior, planned map[string]any) (changed, reset, unchecked []string, liveErr error) {
	var live map[string]any
	liveRead := false
	for key, setting := range accepted {
		if _, typed := owners[key]; typed || !setting.SetOnce {
			continue
		}
		before := prior
		value, declared := planned[key]
		_, held := prior[key]
		if declared && prior[key] == nil && (value != nil || !held) {
			// Absent from state after an import or on a connector older than
			// extra_config, so the connector may already run with this value, and
			// replacing it to set the same value would re-snapshot a live source.
			if !liveRead {
				live, liveErr = r.liveConfig(ctx, state)
				liveRead = true
			}
			if live[key] == nil {
				if value != nil || liveErr != nil {
					unchecked = append(unchecked, fmt.Sprintf("%q", key))
				}
				continue
			}
			if value == nil {
				reset = append(reset, fmt.Sprintf("%q", key))
				continue
			}
			before = live
		}
		if settingChanged(before, planned, key) {
			changed = append(changed, fmt.Sprintf("%q", key))
		}
	}
	sort.Strings(changed)
	sort.Strings(reset)
	sort.Strings(unchecked)
	return changed, reset, unchecked, liveErr
}

// liveConfig returns the connector's current settings.
func (r *BaseConnectorResource) liveConfig(ctx context.Context, state tfsdk.State) (map[string]any, error) {
	var id types.String
	if state.GetAttribute(ctx, path.Root("id"), &id).HasError() || id.ValueString() == "" {
		return nil, errors.New("the connector ID is missing from state")
	}
	ctx, cancel := context.WithTimeout(ctx, api.PlanLookupTimeout)
	defer cancel()
	if r.config.GetConnectorType() == ConnectorTypeDestination {
		destination, err := r.client.GetDestination(ctx, id.ValueString())
		if err != nil || destination == nil {
			return nil, liveReadError(err)
		}
		return destination.Config, nil
	}
	source, err := r.client.GetSource(ctx, id.ValueString())
	if err != nil || source == nil {
		return nil, liveReadError(err)
	}
	return source.Config, nil
}

// liveReadError names why a connector read returned nothing: an error, or no
// connector (deleted outside Terraform).
func liveReadError(err error) error {
	if err != nil {
		return err
	}
	return errors.New("the connector was not found")
}

// settingChanged reports whether key differs between two extra_config values,
// counting a value in the form the API stores it (true as "true") as the same,
// and a null as absent.
func settingChanged(before, after map[string]any, key string) bool {
	was, is := before[key], after[key]
	if was == nil || is == nil {
		return was != is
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
	const unchecked = " Unsupported keys may be ignored on save. Changes to settings that can only be set at creation are not planned as a replacement. Plan again before applying such changes."
	if err != nil {
		diags.AddAttributeWarning(attribute, "extra_config keys were not checked",
			fmt.Sprintf("Could not read the settings your Streamkap service accepts for this connector: %s.", err)+unchecked)
		return nil, diags
	}
	if accepted == nil {
		diags.AddAttributeWarning(attribute, "extra_config keys were not checked",
			fmt.Sprintf("Your Streamkap service does not list the %s connector (GET /%s/connectors?connector_code=%s).", code, entity, code)+unchecked)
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
