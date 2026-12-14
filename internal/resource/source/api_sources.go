package source

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/defaults"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/streamkap-com/terraform-provider-streamkap/internal/generated"
	"github.com/streamkap-com/terraform-provider-streamkap/internal/resource/connector"
	"github.com/streamkap-com/terraform-provider-streamkap/internal/resource/shared"
)

const oauthGrantAttr = "oauth_grant_id"

type apiSourceConfig struct {
	generated.APISource

	// The generated schema is built once per config; secrets are its
	// Sensitive string attributes.
	once    sync.Once
	schema  schema.Schema
	secrets []string
}

var _ connector.ConnectorConfig = (*apiSourceConfig)(nil)
var _ connector.ConnectorConfigValidator = (*apiSourceConfig)(nil)
var _ connector.ConnectorConfigRequestFilter = (*apiSourceConfig)(nil)
var _ connector.ConnectorConfigPlanAdjuster = (*apiSourceConfig)(nil)
var _ connector.ConnectorConfigKeepsConfiguredForm = (*apiSourceConfig)(nil)
var _ connector.ConnectorConfigResponseDecoder = (*apiSourceConfig)(nil)

func (c *apiSourceConfig) GetSchema() schema.Schema {
	c.once.Do(func() {
		c.schema = c.Schema()
		c.secrets = shared.SensitiveStringAttrNames(c.schema)
	})
	return c.schema
}

func (c *apiSourceConfig) sensitiveAttrNames() []string {
	c.GetSchema()
	return c.secrets
}

func (c *apiSourceConfig) GetFieldMappings() map[string]string { return c.FieldMappings }
func (c *apiSourceConfig) GetConnectorType() connector.ConnectorType {
	return connector.ConnectorTypeSource
}
func (c *apiSourceConfig) GetConnectorCode() string { return c.Code }
func (c *apiSourceConfig) GetResourceName() string  { return "source_" + c.Code }
func (c *apiSourceConfig) NewModelInstance() any    { return c.NewModel() }

// normalizedFields are, per vendor, the attributes whose value the backend's
// config model rewrites before storing it (validators in
// app/services/api_sources/vendors/<vendor>.py): IDs lose dashes or act_,
// hosts gain or lose their scheme and case, strings are stripped, resolved IDs
// are pinned into JSON definitions, and an empty optional list or string is
// stored as unset. Every vendor with a
// backfill_start also stores it as a UTC datetime.
var normalizedFields = map[string][]string{
	"facebook_ads":          {"account_id", "account_ids", "app_id"},
	"google_ads":            {"customer_id", "login_customer_id", "customer_ids", "client_id"},
	"google_analytics":      {"property_id", "property_ids"},
	"hubspot":               {"properties"},
	"netsuite":              {"account_id"},
	"salesforce":            {"domain"},
	"stripe":                {"api_version"},
	"zendesk":               {"subdomain"},
	"ada":                   {"instance_host"},
	"cj_affiliate":          {"company_id", "company_ids"},
	"freshdesk":             {"domain"},
	"google_search_console": {"client_id", "site_urls"},
	// The backend pins each definition's resolved IDs into these JSON lists.
	"google_sheets": {"client_id", "sheets"},
	"insiderone":    {"partner_name"},
	"pendo":         {"app_ids"},
	"salesforce_commerce": {"short_code", "organization_id", "instance_hostname", "client_id", "ocapi_client_id", "bm_user_login",
		"site_ids", "customer_list_ids", "custom_object_types", "inventory_list_ids"},
	"sharepoint": {"tenant_id", "client_id", "sharepoint_sources"},
	"shopify":    {"shop"},
	"tiktok_ads": {"advertiser_id", "advertiser_ids", "sandbox_timezone"},
}

// ConfiguredFormFields keeps the configured spelling of the values the
// backend normalizes (see connector.ConnectorConfigKeepsConfiguredForm).
// backfill_start is one wherever the vendor has it.
func (c *apiSourceConfig) ConfiguredFormFields() []string {
	fields := normalizedFields[c.Code]
	if _, ok := c.GetSchema().Attributes["backfill_start"]; ok {
		fields = append([]string{"backfill_start"}, fields...)
	}
	return fields
}

// DecodeResponseConfig splits the lists the backend stores joined with commas.
// An empty one reads as null: the backend treats an empty optional list as
// unset, and a configured [] is kept by ConfiguredFormFields.
func (c *apiSourceConfig) DecodeResponseConfig(config map[string]any) {
	for name, attribute := range c.GetSchema().Attributes {
		if _, isList := attribute.(schema.ListAttribute); !isList {
			continue
		}
		apiField := c.FieldMappings[name]
		stored, ok := config[apiField].(string)
		if !ok {
			continue
		}
		var items []any
		for _, item := range strings.Split(stored, ",") {
			if item = strings.TrimSpace(item); item != "" {
				items = append(items, item)
			}
		}
		if items == nil {
			config[apiField] = nil
			continue
		}
		config[apiField] = items
	}
}

// conditionValues captures every condition field, and the fields they gate.
func (c *apiSourceConfig) conditionValues(model any, extra ...string) map[string]attr.Value {
	names := make([]string, 0, len(c.Conditions)*2+len(extra))
	for _, condition := range c.Conditions {
		names = append(names, condition.Field, condition.ConditionField)
	}
	return shared.CaptureFields(model, append(names, extra...))
}

// shown reports whether a condition holds; known is false while its condition
// field is still unknown at plan time.
func shown(condition generated.APICondition, values map[string]attr.Value) (show bool, value string, known bool) {
	if field := values[condition.ConditionField]; field != nil && field.IsUnknown() {
		return false, "", false
	}
	value = conditionString(values[condition.ConditionField])
	if value == "" {
		value = condition.ConditionDefault
	}
	return slices.Contains(condition.ConditionValues, value), value, true
}

func (c *apiSourceConfig) ValidateConfiguration(model any, prior any) diag.Diagnostics {
	var diags diag.Diagnostics
	var extra []string
	if c.OAuth.Enabled() {
		extra = c.grantFields()
	}
	for _, requirement := range c.Requirements {
		extra = append(extra, requirement.Field, requirement.ConditionField)
	}
	for _, dependency := range c.Dependencies {
		extra = append(extra, dependency.Field)
		extra = append(extra, dependency.Requires...)
	}
	values := c.conditionValues(model, extra...)
	c.fillSchemaDefaults(values)
	if c.OAuth.Enabled() && prior == nil {
		diags.Append(c.validateOAuthGrant(values, nil)...)
	}
	if c.OAuth.Enabled() && prior != nil && c.OAuth.AuthModeField != "" {
		// Each Connect flow stores its own grant, so a switch between two of
		// them needs a new one as much as a switch from a pasted mode.
		before := shared.CaptureFields(prior, []string{c.OAuth.AuthModeField, oauthGrantAttr})
		if mode, known := c.authMode(before); known {
			if planned, plannedKnown := c.authMode(values); plannedKnown && planned != mode {
				diags.Append(c.validateOAuthGrant(values, before[oauthGrantAttr])...)
			}
		}
	}
	var priorValues map[string]attr.Value
	if prior != nil {
		priorValues = c.conditionValues(prior, extra...)
	}
	if prior != nil && len(c.hostFields()) > 0 {
		diags.Append(c.validateHostChange(values, priorValues)...)
	}
	if prior != nil && c.importedGrant(values, priorValues) {
		flow, _ := c.connectFlow(values)
		diags.AddAttributeWarning(path.Root(oauthGrantAttr), "oauth_grant_id treated as already used",
			"This "+c.DisplayName+" source has no grant in state, so it was imported, and a grant left in its configuration "+
				"is usually the one its create already spent. Terraform records it without sending it, and the source keeps its "+
				"connection. To reconnect: "+c.newGrantSteps(flow))
	}
	secrets := c.sensitiveAttrNames()
	missing := map[string]bool{}
	for _, condition := range c.Conditions {
		show, conditionValue, known := shown(condition, values)
		if !known {
			continue
		}
		value := values[condition.Field]
		if show && condition.Required && isUnset(value) && !missing[condition.Field] {
			missing[condition.Field] = true
			diags.AddAttributeError(path.Root(condition.Field), "Missing API source value", condition.Field+" is required when "+condition.ConditionField+" is "+conditionValue+".")
		}
		// The backend refuses a secret typed for another auth mode. In OAuth
		// mode the grant may use secrets the form hides, so only the pasted
		// modes, where the form shows exactly the secrets they sign in with,
		// are checked.
		if !show && slices.Contains(secrets, condition.Field) && c.AuthModeField != "" && condition.ConditionField == c.AuthModeField &&
			conditionValue != "" && !c.isConnectMode(conditionValue) && isSet(value) {
			diags.AddAttributeError(path.Root(condition.Field), "API source value for another auth mode", condition.Field+" is not used when "+condition.ConditionField+" is "+conditionValue+"; remove it, or switch "+condition.ConditionField+".")
		}
	}
	for _, dependency := range c.Dependencies {
		if !isSet(values[dependency.Field]) {
			continue
		}
		for _, name := range dependency.Requires {
			if isUnset(values[name]) && !missing[name] {
				missing[name] = true
				diags.AddAttributeError(path.Root(name), "Missing API source value", name+" is required when "+dependency.Field+" is set.")
			}
		}
	}
	for _, requirement := range c.Requirements {
		holds, reason, known := requirementHolds(requirement, values[requirement.ConditionField])
		if !known || !holds {
			continue
		}
		if isUnset(values[requirement.Field]) && !missing[requirement.Field] {
			missing[requirement.Field] = true
			diags.AddAttributeError(path.Root(requirement.Field), "Missing API source value", requirement.Field+" is required when "+reason+".")
		}
		if number, ok := numberValue(values[requirement.Field]); ok {
			if requirement.HasMinimum && number < requirement.Minimum {
				diags.AddAttributeError(path.Root(requirement.Field), "API source value out of range",
					fmt.Sprintf("%s must be at least %v when %s.", requirement.Field, requirement.Minimum, reason))
			}
			if requirement.HasMaximum && number > requirement.Maximum {
				diags.AddAttributeError(path.Root(requirement.Field), "API source value out of range",
					fmt.Sprintf("%s must be at most %v when %s.", requirement.Field, requirement.Maximum, reason))
			}
		}
	}
	return diags
}

// hasSchemaDefault reports whether an attribute has a schema default.
func (c *apiSourceConfig) hasSchemaDefault(name string) bool {
	switch attribute := c.GetSchema().Attributes[name].(type) {
	case schema.StringAttribute:
		return attribute.Default != nil
	case schema.BoolAttribute:
		return attribute.Default != nil
	case schema.Int64Attribute:
		return attribute.Default != nil
	}
	return false
}

// fillSchemaDefaults sets each null value to its attribute's schema default:
// configuration leaves a defaulted attribute null, but the plan, and so the
// request, carries the default (an unset SharePoint cloud is "global").
func (c *apiSourceConfig) fillSchemaDefaults(values map[string]attr.Value) {
	ctx := context.Background()
	for name, value := range values {
		if value == nil || !value.IsNull() {
			continue
		}
		switch attribute := c.GetSchema().Attributes[name].(type) {
		case schema.StringAttribute:
			if attribute.Default != nil {
				var response defaults.StringResponse
				attribute.Default.DefaultString(ctx, defaults.StringRequest{}, &response)
				values[name] = response.PlanValue
			}
		case schema.BoolAttribute:
			if attribute.Default != nil {
				var response defaults.BoolResponse
				attribute.Default.DefaultBool(ctx, defaults.BoolRequest{}, &response)
				values[name] = response.PlanValue
			}
		case schema.Int64Attribute:
			if attribute.Default != nil {
				var response defaults.Int64Response
				attribute.Default.DefaultInt64(ctx, defaults.Int64Request{}, &response)
				values[name] = response.PlanValue
			}
		}
	}
}

// requirementHolds reports whether a requirement's rule requires its field for
// the condition field's value, with the reason in words; known is false while
// that value is unknown at plan time.
func requirementHolds(requirement generated.APIRequirement, value attr.Value) (holds bool, reason string, known bool) {
	if value == nil || value.IsUnknown() {
		return false, "", false
	}
	matches := requirement.UnsetHolds
	if !value.IsNull() {
		matches = slices.ContainsFunc(conditionStrings(value), func(item string) bool { return slices.Contains(requirement.ConditionValues, item) })
	}
	verb, negated := " is ", " is not "
	if _, isList := value.(types.List); isList {
		verb, negated = " contains ", " does not contain "
	}
	if requirement.Otherwise {
		verb, matches = negated, !matches
	}
	return matches, requirement.ConditionField + verb + strings.Join(requirement.ConditionValues, " or "), true
}

// numberValue is a known, set numeric value.
func numberValue(value attr.Value) (float64, bool) {
	switch v := value.(type) {
	case types.Int64:
		return float64(v.ValueInt64()), !v.IsNull() && !v.IsUnknown()
	case types.Float64:
		return v.ValueFloat64(), !v.IsNull() && !v.IsUnknown()
	}
	return 0, false
}

// conditionStrings is a condition field's value as strings: a list's items,
// or the one scalar value.
func conditionStrings(value attr.Value) []string {
	list, isList := value.(types.List)
	if !isList {
		return []string{conditionString(value)}
	}
	items := make([]string, 0, len(list.Elements()))
	for _, element := range list.Elements() {
		items = append(items, conditionString(element))
	}
	return items
}

// isSet and isUnset are false for a value unknown at plan time.
func isSet(value attr.Value) bool {
	return value != nil && !value.IsUnknown() && !value.IsNull() && !emptyValue(value)
}

func isUnset(value attr.Value) bool {
	return value != nil && !value.IsUnknown() && (value.IsNull() || emptyValue(value))
}

// PlanAdjustments plans form-gated fields the configuration leaves unset.
// They are Computed so that values an OAuth grant filled in survive, but a
// field the user removed must otherwise be planned null. The backend drops a
// previous auth mode's secrets itself; without the null, state would keep the
// stale value, since Read refills a secret the API echoes as null. In OAuth
// mode the form does not say which hidden fields the grant fills, so they are
// kept while the grant is unchanged, and planned unknown when a new grant is
// sent, so state takes whatever the backend then holds. Only a source already
// in OAuth mode has grant-filled values to keep; coming from a pasted mode,
// those fields hold that mode's secrets.
func (c *apiSourceConfig) PlanAdjustments(config any, state any) (unset []string, unknown []string) {
	values := c.conditionValues(config, oauthGrantAttr)
	newGrant := false
	if grant := values[oauthGrantAttr]; grant != nil && !grant.IsNull() {
		newGrant = state == nil || grant.IsUnknown() || !grant.Equal(shared.CaptureFields(state, []string{oauthGrantAttr})[oauthGrantAttr])
	}
	priorMode, priorKnown := "", false
	if state != nil && c.OAuth.AuthModeField != "" {
		priorMode, priorKnown = c.authMode(shared.CaptureFields(state, []string{c.OAuth.AuthModeField}))
	}
	for _, condition := range c.Conditions {
		show, value, known := shown(condition, values)
		field := values[condition.Field]
		// A field with a schema default is planned that default, which the
		// backend stores too.
		if !known || field == nil || !field.IsNull() || c.hasSchemaDefault(condition.Field) {
			continue
		}
		if !show && condition.ConditionField == c.OAuth.AuthModeField && c.isConnectMode(value) {
			if newGrant {
				unknown = append(unknown, condition.Field)
				continue
			}
			// Only the same flow's grant filled them: another mode's values
			// are that mode's secrets.
			if priorKnown && priorMode == value {
				continue
			}
		}
		unset = append(unset, condition.Field)
	}
	return unset, unknown
}

// authMode is the auth mode values select, its default when unset; known is
// false while it is unknown at plan time.
func (c *apiSourceConfig) authMode(values map[string]attr.Value) (mode string, known bool) {
	if field := values[c.OAuth.AuthModeField]; field != nil && field.IsUnknown() {
		return "", false
	}
	if mode = conditionString(values[c.OAuth.AuthModeField]); mode == "" {
		mode = c.OAuth.AuthModeDefault
	}
	return mode, true
}

// isConnectMode reports whether an auth mode signs in through Connect.
func (c *apiSourceConfig) isConnectMode(mode string) bool {
	_, ok := c.OAuth.Flow(mode)
	return ok
}

// connectFlow is the Connect flow values select; ok is false while the auth
// mode is unknown or a pasted-credential one. A vendor without an auth mode
// has a single flow.
func (c *apiSourceConfig) connectFlow(values map[string]attr.Value) (flow generated.APIOAuthFlow, ok bool) {
	mode := ""
	if c.OAuth.AuthModeField != "" {
		var known bool
		if mode, known = c.authMode(values); !known {
			return flow, false
		}
	}
	return c.OAuth.Flow(mode)
}

// hostFields are the fields a grant is authorized for.
func (c *apiSourceConfig) hostFields() []string {
	var fields []string
	for _, field := range []string{c.OAuth.HostField, c.OAuth.HostScopeField} {
		if field != "" {
			fields = append(fields, field)
		}
	}
	return fields
}

// validateOAuthGrant requires the Connect handoff on a create in a Connect
// mode, and on an update that switches into one: the consent step runs in a
// browser, which Terraform cannot drive. spent is the prior grant, which the
// backend consumed and cannot reuse.
func (c *apiSourceConfig) validateOAuthGrant(values map[string]attr.Value, spent attr.Value) diag.Diagnostics {
	var diags diag.Diagnostics
	flow, ok := c.connectFlow(values)
	if !ok {
		return diags
	}
	grant := values[oauthGrantAttr]
	if grant != nil && (grant.IsUnknown() || (isSet(grant) && (spent == nil || !grant.Equal(spent)))) {
		return diags
	}
	summary := c.DisplayName + " sign-in needs an OAuth grant"
	detail := "Terraform cannot complete the browser consent of Connect with " + c.DisplayName + ". "
	if c.OAuth.AuthModeField == "" {
		detail = c.DisplayName + " has no pasted-credential mode: it signs in only through Connect with " + c.DisplayName + ", which Terraform cannot complete. "
	}
	detail += c.newGrantSteps(flow)
	if c.OAuth.AuthModeField != "" {
		detail += " Or choose another " + c.OAuth.AuthModeField + "."
	}
	if !flow.BrowserPicker {
		detail += " Alternatively, create the source in the Streamkap UI and import it."
	}
	diags.AddAttributeError(path.Root(oauthGrantAttr), summary, detail)
	return diags
}

// validateHostChange refuses a new host (the Zendesk subdomain, the SharePoint
// cloud and tenant) without a new grant while the source stays on one Connect
// flow: the stored grant was authorized for the old account, and the backend
// rejects the update. A pasted-credential mode uses the same field freely, and
// a switch of mode is validateOAuthGrant's.
func (c *apiSourceConfig) validateHostChange(values, prior map[string]attr.Value) diag.Diagnostics {
	var diags diag.Diagnostics
	flow, ok := c.connectFlow(values)
	if before, priorOK := c.connectFlow(prior); !ok || !priorOK || before != flow {
		return diags
	}
	if grant := values[oauthGrantAttr]; grant != nil && (grant.IsUnknown() || (isSet(grant) && !grant.Equal(prior[oauthGrantAttr]))) {
		return diags
	}
	for _, field := range c.hostFields() {
		host, before := values[field], prior[field]
		if !isSet(host) || !isSet(before) || host.Equal(before) {
			continue
		}
		diags.AddAttributeError(path.Root(field), "Changing "+field+" needs a new OAuth grant",
			"The current grant was authorized for the previous "+field+". "+c.newGrantSteps(flow))
	}
	return diags
}

// importedGrant reports a configured grant on a source that already signs in through OAuth, keeps its host, and has
// no grant in state: an imported one. Its configuration was usually written for the create the import replaced (the
// recovery from a create whose response was lost), so the grant is the spent one, and sending it fails the update. A
// grant that switches into OAuth, moves the host, or replaces one in state is new and still sent.
func (c *apiSourceConfig) importedGrant(planned, prior map[string]attr.Value) bool {
	if !c.OAuth.Enabled() || !isSet(planned[oauthGrantAttr]) || !isUnset(prior[oauthGrantAttr]) {
		return false
	}
	flow, ok := c.connectFlow(planned)
	if before, priorOK := c.connectFlow(prior); !ok || !priorOK || before != flow {
		return false
	}
	for _, field := range c.hostFields() {
		host, before := planned[field], prior[field]
		if !isSet(host) || !isSet(before) || !host.Equal(before) {
			return false
		}
	}
	return true
}

// grantFields are the attributes importedGrant reads.
func (c *apiSourceConfig) grantFields() []string {
	fields := []string{oauthGrantAttr}
	if c.OAuth.AuthModeField != "" {
		fields = append(fields, c.OAuth.AuthModeField)
	}
	return append(fields, c.hostFields()...)
}

// newGrantSteps says how to get a new grant for flow and use it: the CLI
// handoff, or the Streamkap UI for a flow whose Connect ends in a browser file
// picker, which the CLI cannot run.
func (c *apiSourceConfig) newGrantSteps(flow generated.APIOAuthFlow) string {
	if flow.BrowserPicker {
		return "With " + c.OAuth.AuthModeField + " = \"" + flow.AuthModeValue + "\", Connect with " + c.DisplayName +
			" ends in a file picker that only the Streamkap UI runs: connect the source there and import it."
	}
	return "Run Connect with " + c.DisplayName + " in the Streamkap UI, or run " + flow.ConnectCommand +
		", open the returned authorize_url, then run `streamkap sources poll-source-oauth-grant " + c.Code + " --state <state>`. " +
		"Set oauth_grant_id to the returned grant and apply within 10 minutes."
}

// FilterRequestConfig shapes the config body to the API-source contract. A
// create omits unset fields. An update resends every secret the current
// auth mode shows, so a changed location (Salesforce domain, NetSuite
// account_id) never pairs with a kept secret, which the backend refuses. It
// omits an unchanged secret the form hides, which the grant filled and the
// backend may have rotated since, one planned unknown for a new grant to
// fill, an unchanged oauth_grant_id, which is spent, and an imported source's
// configured grant (importedGrant). An explicit null still clears a secret the
// configuration removed.
func (c *apiSourceConfig) FilterRequestConfig(configMap map[string]any, plan any, state any) {
	if state == nil {
		for key, value := range configMap {
			if value == nil {
				delete(configMap, key)
			}
		}
		return
	}
	secrets := c.sensitiveAttrNames()
	planned := shared.CaptureFields(plan, secrets)
	prior := shared.CaptureFields(state, secrets)
	values := c.conditionValues(plan)
	if apiField, ok := c.FieldMappings[oauthGrantAttr]; ok && c.importedGrant(c.conditionValues(plan, c.grantFields()...), c.conditionValues(state, c.grantFields()...)) {
		delete(configMap, apiField)
	}
	for _, name := range secrets {
		apiField, ok := c.FieldMappings[name]
		if !ok {
			continue
		}
		if name != oauthGrantAttr && c.showsField(name, values) {
			continue
		}
		before, after := prior[name], planned[name]
		if before == nil || after == nil || after.IsUnknown() || before.Equal(after) || (name == oauthGrantAttr && !isSet(after)) {
			delete(configMap, apiField)
		}
	}
}

// showsField reports whether the form shows a field for the planned values: a
// field no condition gates is always shown.
func (c *apiSourceConfig) showsField(name string, values map[string]attr.Value) bool {
	for _, condition := range c.Conditions {
		if condition.Field == name {
			show, _, known := shown(condition, values)
			return show && known
		}
	}
	return true
}

func conditionString(value attr.Value) string {
	switch v := value.(type) {
	case types.String:
		if !v.IsNull() && !v.IsUnknown() {
			return v.ValueString()
		}
	case types.Bool:
		if !v.IsNull() && !v.IsUnknown() {
			if v.ValueBool() {
				return "true"
			}
			return "false"
		}
	}
	return ""
}

func emptyValue(value attr.Value) bool {
	switch v := value.(type) {
	case types.String:
		return v.ValueString() == ""
	case types.List:
		return len(v.Elements()) == 0
	}
	return false
}

// apiSources is every API source the provider registers (APISourceResources),
// so streamkap_pipeline refuses exactly the sources that exist.
var apiSources = []generated.APISource{
	generated.SourceHubspotAPISource,
	generated.SourceSalesforceAPISource,
	generated.SourceNetsuiteAPISource,
	generated.SourceStripeAPISource,
	generated.SourceZendeskAPISource,
	generated.SourceGoogleAnalyticsAPISource,
	generated.SourceFacebookAdsAPISource,
	generated.SourceGoogleAdsAPISource,
	generated.SourceAdaAPISource,
	generated.SourceCjAffiliateAPISource,
	generated.SourceFreshdeskAPISource,
	generated.SourceGoogleSearchConsoleAPISource,
	generated.SourceGoogleSheetsAPISource,
	generated.SourceInsideroneAPISource,
	generated.SourcePendoAPISource,
	generated.SourcePipedriveAPISource,
	generated.SourceSalesforceCommerceAPISource,
	generated.SourceSharepointAPISource,
	generated.SourceShopifyAPISource,
	generated.SourceTiktokAdsAPISource,
}

// IsAPISourceConnector reports whether connector is an API source's code. An API source has no pipeline: its
// topics reach a destination through streamkap_topic_destination.
func IsAPISourceConnector(connector string) bool {
	for _, source := range apiSources {
		if source.Code == connector {
			return true
		}
	}
	return false
}

func newAPISource(source generated.APISource) resource.Resource {
	return connector.NewBaseConnectorResource(&apiSourceConfig{APISource: source})
}

// APISourceResources is the constructor of every API source resource.
func APISourceResources() []func() resource.Resource {
	constructors := make([]func() resource.Resource, 0, len(apiSources))
	for _, source := range apiSources {
		constructors = append(constructors, func() resource.Resource { return newAPISource(source) })
	}
	return constructors
}

func NewHubSpotResource() resource.Resource { return newAPISource(generated.SourceHubspotAPISource) }
func NewSalesforceResource() resource.Resource {
	return newAPISource(generated.SourceSalesforceAPISource)
}
func NewNetSuiteResource() resource.Resource { return newAPISource(generated.SourceNetsuiteAPISource) }
func NewStripeResource() resource.Resource   { return newAPISource(generated.SourceStripeAPISource) }
func NewZendeskResource() resource.Resource  { return newAPISource(generated.SourceZendeskAPISource) }
func NewGoogleAnalyticsResource() resource.Resource {
	return newAPISource(generated.SourceGoogleAnalyticsAPISource)
}
func NewFacebookAdsResource() resource.Resource {
	return newAPISource(generated.SourceFacebookAdsAPISource)
}
func NewGoogleAdsResource() resource.Resource {
	return newAPISource(generated.SourceGoogleAdsAPISource)
}
func NewAdaResource() resource.Resource { return newAPISource(generated.SourceAdaAPISource) }
func NewCJAffiliateResource() resource.Resource {
	return newAPISource(generated.SourceCjAffiliateAPISource)
}
func NewFreshdeskResource() resource.Resource {
	return newAPISource(generated.SourceFreshdeskAPISource)
}
func NewGoogleSearchConsoleResource() resource.Resource {
	return newAPISource(generated.SourceGoogleSearchConsoleAPISource)
}
func NewGoogleSheetsResource() resource.Resource {
	return newAPISource(generated.SourceGoogleSheetsAPISource)
}
func NewInsiderOneResource() resource.Resource {
	return newAPISource(generated.SourceInsideroneAPISource)
}
func NewPendoResource() resource.Resource { return newAPISource(generated.SourcePendoAPISource) }
func NewPipedriveResource() resource.Resource {
	return newAPISource(generated.SourcePipedriveAPISource)
}
func NewSalesforceCommerceResource() resource.Resource {
	return newAPISource(generated.SourceSalesforceCommerceAPISource)
}
func NewSharePointResource() resource.Resource {
	return newAPISource(generated.SourceSharepointAPISource)
}
func NewShopifyResource() resource.Resource { return newAPISource(generated.SourceShopifyAPISource) }
func NewTikTokAdsResource() resource.Resource {
	return newAPISource(generated.SourceTiktokAdsAPISource)
}
