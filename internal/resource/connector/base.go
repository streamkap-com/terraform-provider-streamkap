// Package connector provides a generic base resource implementation for Streamkap
// source and destination connectors in the Terraform provider.
//
// # Architecture
//
// This package implements the base layer of the three-layer architecture:
//
//  1. Generated Schemas (internal/generated/) - Auto-generated from backend config
//  2. Thin Wrappers (internal/resource/source/, destination/) - ~55 LOC each
//  3. Shared Base Resource (this package) - Generic CRUD with reflection
//
// The BaseConnectorResource implements the Terraform Plugin Framework interfaces
// and uses reflection-based marshaling to convert between Terraform state and
// API payloads, eliminating the need for per-connector CRUD implementations.
//
// # Key Components
//
// ConnectorConfig interface: Each connector wrapper must implement this interface
// to provide its schema, field mappings, connector type, and model factory.
//
// BaseConnectorResource: The generic resource implementation that handles Create,
// Read, Update, Delete, and ImportState operations for all connectors.
//
// # Reflection-Based Marshaling
//
// The modelToConfigMap and configMapToModel functions use Go reflection to:
//   - Convert Terraform model structs to API request maps (for Create/Update)
//   - Convert API response maps back to Terraform model structs (for Read)
//
// This approach eliminates ~400 LOC of manual type conversion per connector
// while maintaining type safety through compile-time interface checks.
//
// # Usage
//
// Connector wrappers create a BaseConnectorResource via NewBaseConnectorResource:
//
//	func NewSourcePostgreSQL() resource.Resource {
//	    return connector.NewBaseConnectorResource(&Config{})
//	}
//
// Where Config implements the ConnectorConfig interface with the connector-specific
// schema and field mappings.
package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/defaults"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"

	"github.com/streamkap-com/terraform-provider-streamkap/internal/api"
	"github.com/streamkap-com/terraform-provider-streamkap/internal/helper"
	"github.com/streamkap-com/terraform-provider-streamkap/internal/resource/shared"
)

// ConnectorType represents the type of connector (source or destination).
type ConnectorType string

const (
	// ConnectorTypeSource indicates a source connector.
	ConnectorTypeSource ConnectorType = "source"
	// ConnectorTypeDestination indicates a destination connector.
	ConnectorTypeDestination ConnectorType = "destination"
)

// ConnectorConfig is the interface that each connector must implement to provide
// its schema, field mappings, and metadata to the base resource.
type ConnectorConfig interface {
	// GetSchema returns the Terraform schema for this connector.
	GetSchema() schema.Schema

	// GetFieldMappings returns a map from Terraform attribute names to API field names.
	// Example: "database_hostname" -> "database.hostname.user.defined"
	GetFieldMappings() map[string]string

	// GetConnectorType returns whether this is a "source" or "destination".
	GetConnectorType() ConnectorType

	// GetConnectorCode returns the connector code (e.g., "postgresql", "snowflake").
	GetConnectorCode() string

	// GetResourceName returns the full resource name (e.g., "source_postgresql").
	GetResourceName() string

	// NewModelInstance creates a new instance of the connector's model struct.
	// This is needed for reflection-based operations.
	NewModelInstance() any
}

// ConnectorConfigValidator checks the planned model at plan time. prior is the
// prior state model, nil on Create.
type ConnectorConfigValidator interface {
	ValidateConfiguration(model any, prior any) diag.Diagnostics
}

// ConnectorConfigRequestFilter lets a connector adjust the config it sends.
// state is nil on Create and the prior state model on Update.
type ConnectorConfigRequestFilter interface {
	FilterRequestConfig(configMap map[string]any, plan any, state any)
}

// ConnectorConfigPlanAdjuster names attributes whose planned value must be
// null or unknown, given the configuration and the prior state (nil on Create).
type ConnectorConfigPlanAdjuster interface {
	PlanAdjustments(config any, state any) (unset []string, unknown []string)
}

// ConnectorConfigResponseDecoder rewrites a response config into the shapes the
// model reads, before it is mapped (API sources store lists as CSV strings).
type ConnectorConfigResponseDecoder interface {
	DecodeResponseConfig(config map[string]any)
}

// ConnectorConfigKeepsConfiguredForm names the attributes whose value the
// backend normalizes before echoing it (a date stored as a UTC datetime, an ID
// with its dashes removed, an empty list as unset). For those, the configured
// spelling is kept in state while the backend still echoes the normalized form
// recorded at apply time; any other echo is real drift and replaces it. Every
// other attribute takes its echo, so a value the backend dropped or rewrote
// shows as a change.
type ConnectorConfigKeepsConfiguredForm interface {
	ConfiguredFormFields() []string
}

// configuredFormKey is the private-state key holding, per attribute, the
// normalized echo recorded when the configured spelling was kept.
const configuredFormKey = "configured_form_echo"

// ConnectorConfigWithJSONStringFields is an optional interface that connectors
// can implement to specify fields that should be serialized as JSON strings
// when sent to the API, rather than as nested objects.
// This is needed for fields where the backend expects a JSON string (textarea control)
// but Terraform uses a nested map for better UX.
type ConnectorConfigWithJSONStringFields interface {
	// GetJSONStringFields returns a list of Terraform attribute names that should
	// be serialized as JSON strings when sent to the API.
	// Example: []string{"topics_config_map"} means the nested map should be
	// JSON-stringified before sending to the API.
	GetJSONStringFields() []string
}

// Ensure BaseConnectorResource satisfies framework interfaces.
var (
	_ resource.Resource                = &BaseConnectorResource{}
	_ resource.ResourceWithConfigure   = &BaseConnectorResource{}
	_ resource.ResourceWithImportState = &BaseConnectorResource{}
	_ resource.ResourceWithModifyPlan  = &BaseConnectorResource{}
)

// BaseConnectorResource is a generic resource implementation for connectors.
// It implements the standard Terraform Resource interface and uses ConnectorConfig
// for connector-specific behavior.
type BaseConnectorResource struct {
	client api.StreamkapAPI
	config ConnectorConfig
}

// NewBaseConnectorResource creates a new BaseConnectorResource with the given config.
func NewBaseConnectorResource(config ConnectorConfig) resource.Resource {
	return &BaseConnectorResource{
		config: config,
	}
}

// Metadata returns the resource type name.
func (r *BaseConnectorResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.config.GetResourceName()
}

// Schema returns the schema for this resource.
func (r *BaseConnectorResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	baseSchema := r.config.GetSchema()
	// A config may cache its schema; the alias rewrite below must not reach it.
	baseSchema.Attributes = maps.Clone(baseSchema.Attributes)
	// Alias defaults must wait until ModifyPlan. Applying them earlier marks
	// computed fields unknown even when the alias resolves to unchanged state.
	mappings := r.config.GetFieldMappings()
	for alias, attribute := range baseSchema.Attributes {
		if attribute.GetDeprecationMessage() == "" {
			continue
		}
		for canonical, apiField := range mappings {
			if canonical == alias || apiField != mappings[alias] {
				continue
			}
			switch a := baseSchema.Attributes[canonical].(type) {
			case schema.StringAttribute:
				if a.Default != nil {
					a.Default = nil
					a.PlanModifiers = append(a.PlanModifiers, stringplanmodifier.UseStateForUnknown())
					baseSchema.Attributes[canonical] = a
				}
			case schema.BoolAttribute:
				if a.Default != nil {
					a.Default = nil
					a.PlanModifiers = append(a.PlanModifiers, boolplanmodifier.UseStateForUnknown())
					baseSchema.Attributes[canonical] = a
				}
			case schema.Int64Attribute:
				if a.Default != nil {
					a.Default = nil
					a.PlanModifiers = append(a.PlanModifiers, int64planmodifier.UseStateForUnknown())
					baseSchema.Attributes[canonical] = a
				}
			}
		}
	}

	if r.hasSmtChain() {
		baseSchema.Attributes[smtChainAttr] = smtChainAttribute(r.config.GetConnectorType())
	}

	// Add timeouts block to the schema
	baseSchema.Blocks = map[string]schema.Block{
		"timeouts": timeouts.Block(ctx, timeouts.Opts{
			Create: true,
			Read:   true,
			Update: true,
			Delete: true,
		}),
	}

	resp.Schema = baseSchema
}

// ModifyPlan aligns aliases before marshaling: schema defaults can otherwise
// give two attributes different planned values for the same API field.
func (r *BaseConnectorResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	if r.hasSmtChain() {
		planSmtChainIDs(ctx, req, resp)
	}
	model := r.config.NewModelInstance()
	resp.Diagnostics.Append(req.Config.Get(ctx, model)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validator, validates := r.config.(ConnectorConfigValidator)
	adjuster, adjusts := r.config.(ConnectorConfigPlanAdjuster)
	var prior any
	if (validates || adjusts) && !req.State.Raw.IsNull() {
		prior = r.config.NewModelInstance()
		resp.Diagnostics.Append(req.State.Get(ctx, prior)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	if validates {
		resp.Diagnostics.Append(validator.ValidateConfiguration(model, prior)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	extraDiags, replace := r.validateExtraConfig(ctx, model, req.State)
	resp.Diagnostics.Append(extraDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if replace {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root(extraConfigAttr))
	}
	s := r.config.GetSchema()
	if adjusts {
		plan := func(name string, value attr.Value, err error) {
			if err != nil {
				resp.Diagnostics.AddError("Error planning "+r.config.GetResourceName(), fmt.Sprintf("Cannot plan %s: %s.", name, err))
				return
			}
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(name), value)...)
		}
		unset, unknown := adjuster.PlanAdjustments(model, prior)
		for _, name := range unset {
			value, err := nullValue(ctx, s.Attributes[name])
			plan(name, value, err)
		}
		for _, name := range unknown {
			value, err := unknownValue(ctx, s.Attributes[name])
			plan(name, value, err)
		}
		if resp.Diagnostics.HasError() {
			return
		}
	}
	mappings := r.config.GetFieldMappings()
	names := make([]string, 0, len(mappings))
	for name := range mappings {
		names = append(names, name)
	}
	configured := shared.CaptureFields(model, names)
	for alias, attribute := range s.Attributes {
		if attribute.GetDeprecationMessage() == "" {
			continue
		}
		for canonical, apiField := range mappings {
			if canonical == alias || apiField != mappings[alias] {
				continue
			}
			oldValue, newValue := configured[alias], configured[canonical]
			value := oldValue
			if value.IsNull() {
				value = newValue
			}
			if value.IsNull() {
				p := path.Root(canonical)
				switch a := s.Attributes[canonical].(type) {
				case schema.StringAttribute:
					if a.Default != nil {
						var d defaults.StringResponse
						a.Default.DefaultString(ctx, defaults.StringRequest{Path: p}, &d)
						resp.Diagnostics.Append(d.Diagnostics...)
						value = d.PlanValue
					}
				case schema.BoolAttribute:
					if a.Default != nil {
						var d defaults.BoolResponse
						a.Default.DefaultBool(ctx, defaults.BoolRequest{Path: p}, &d)
						resp.Diagnostics.Append(d.Diagnostics...)
						value = d.PlanValue
					}
				case schema.Int64Attribute:
					if a.Default != nil {
						var d defaults.Int64Response
						a.Default.DefaultInt64(ctx, defaults.Int64Request{Path: p}, &d)
						resp.Diagnostics.Append(d.Diagnostics...)
						value = d.PlanValue
					}
				}
			}
			if value.IsNull() || resp.Diagnostics.HasError() {
				continue
			}
			if newValue.IsNull() && s.Attributes[canonical].IsComputed() {
				resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(canonical), value)...)
			}
			if oldValue.IsNull() && attribute.IsComputed() {
				resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(alias), value)...)
			}
		}
	}
}

// Config exposes the connector's ConnectorConfig. Provider-level tests use it to
// cross-check field mappings against the model and schema, which would otherwise
// require reaching into unexported state.
func (r *BaseConnectorResource) Config() ConnectorConfig {
	return r.config
}

// Configure sets the API client for this resource.
func (r *BaseConnectorResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(api.StreamkapAPI)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf("Expected api.StreamkapAPI, got: %T. Please report this issue to the provider developers.", req.ProviderData),
		)
		return
	}
	r.client = client
}

// Create creates a new connector resource.
func (r *BaseConnectorResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Resource",
			"Expected configured API client. Please report this issue to the provider developers.",
		)
		return
	}

	// Get timeout from config
	var timeoutsValue timeouts.Value
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("timeouts"), &timeoutsValue)...)
	if resp.Diagnostics.HasError() {
		return
	}

	createTimeout, diags := timeoutsValue.Create(ctx, helper.DefaultCreateTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Create context with timeout
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()

	// Create a new model instance for this connector
	model := r.config.NewModelInstance()

	// Read Terraform plan data into the model
	resp.Diagnostics.Append(req.Plan.Get(ctx, model)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Capture user-supplied secrets before the API echo can overwrite them, and
	// the defaulted attributes the backend may drop (see shared.DefaultedAttrNames).
	s := r.config.GetSchema()
	secrets := shared.SensitiveStringAttrNames(s)
	plannedSecrets := shared.CaptureFields(model, secrets)
	ctx = withSentSecrets(ctx, plannedSecrets)
	plannedDefaults := shared.CaptureFields(model, shared.DefaultedAttrNames(s))
	plannedForms := shared.CaptureFields(model, r.configuredFormAttrNames())

	// Get name from model
	name := r.getStringField(model, "Name")
	if name == "" {
		resp.Diagnostics.AddError(
			"Missing Required Field",
			"The 'name' field is required but was not provided.",
		)
		return
	}

	// Convert model to config map using field mappings
	configMap, err := r.modelToConfigMap(ctx, model)
	if err != nil {
		resp.Diagnostics.AddError(
			fmt.Sprintf("Error creating %s %s", r.config.GetConnectorType(), r.config.GetConnectorCode()),
			fmt.Sprintf("Unable to marshal configuration: %s", err),
		)
		return
	}

	if filter, ok := r.config.(ConnectorConfigRequestFilter); ok {
		filter.FilterRequestConfig(configMap, model, nil)
	}

	ctx, plannedChain, smtChain, diags := r.smtChainRequest(ctx, req.Plan.GetAttribute, nil)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	var responseChain *[]api.SmtChainItem

	// Never log configMap: it holds decrypted credentials keyed by API field name
	// and bypasses the redaction applied to the request body in internal/api.
	tflog.Debug(ctx, fmt.Sprintf("Creating %s %s", r.config.GetConnectorType(), r.config.GetConnectorCode()))

	// Call the appropriate API based on connector type
	var id string
	var connectorName string
	var connectorCode string
	var connectorStatus string
	var responseClusterID string
	var responseConfig map[string]any

	kcClusterId := r.getStringField(model, "KcClusterId")
	tags := r.getStringSliceField(ctx, model, "Tags")
	var responseTags []string

	switch r.config.GetConnectorType() {
	case ConnectorTypeSource:
		source, err := r.client.CreateSource(ctx, api.Source{
			Name:        name,
			Connector:   r.config.GetConnectorCode(),
			Config:      configMap,
			KcClusterId: kcClusterId,
			Tags:        tags,
			SmtChain:    smtChain,
		})
		if err != nil {
			r.addSaveError(&resp.Diagnostics, fmt.Sprintf("Error creating %s source", r.config.GetConnectorCode()), "Unable to create source", err)
			return
		}
		id = source.ID
		connectorName = source.Name
		connectorCode = source.Connector
		connectorStatus = source.ConnectorStatus
		responseClusterID = source.KcClusterId
		responseConfig = source.Config
		responseTags = source.Tags
		responseChain = source.SmtChain
		addConnectionWarning(ctx, &resp.Diagnostics, source)

	case ConnectorTypeDestination:
		destination, err := r.client.CreateDestination(ctx, api.Destination{
			Name:        name,
			Connector:   r.config.GetConnectorCode(),
			Config:      configMap,
			KcClusterId: kcClusterId,
			Tags:        tags,
			SmtChain:    smtChain,
		})
		if err != nil {
			resp.Diagnostics.AddError(
				fmt.Sprintf("Error creating %s destination", r.config.GetConnectorCode()),
				fmt.Sprintf("Unable to create destination: %s", err),
			)
			return
		}
		id = destination.ID
		connectorName = destination.Name
		connectorCode = destination.Connector
		connectorStatus = destination.ConnectorStatus
		responseClusterID = destination.KcClusterId
		responseConfig = destination.Config
		responseTags = destination.Tags
		responseChain = destination.SmtChain
	}

	// Update model with response data
	r.setStringField(model, "ID", id)
	r.setStringField(model, "Name", connectorName)
	r.setStringField(model, "Connector", connectorCode)
	r.setStringField(model, "ConnectorStatus", connectorStatus)
	// A cluster the server selects is planned unknown; the response names it.
	if cluster := shared.CaptureFields(model, []string{"kc_cluster_id"})["kc_cluster_id"]; cluster != nil && cluster.IsUnknown() {
		r.setStringField(model, "KcClusterId", responseClusterID)
	}
	r.setStringSliceField(model, "Tags", normalizeTagsResponse(tags, responseTags))
	r.configMapToModel(ctx, responseConfig, model)
	shared.PreserveKnownFields(model, plannedSecrets)
	shared.FillNullFields(model, plannedDefaults)
	if r.keepsConfiguredForm() {
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, configuredFormKey, keepConfiguredForms(model, plannedForms))...)
	}

	// Save data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
	resp.Diagnostics.Append(r.setSmtChainApplied(ctx, &resp.State, plannedChain, responseChain)...)
}

// Read reads the connector resource.
func (r *BaseConnectorResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Resource",
			"Expected configured API client. Please report this issue to the provider developers.",
		)
		return
	}

	// Get timeout from state (Read runs without a config on refresh)
	var timeoutsValue timeouts.Value
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("timeouts"), &timeoutsValue)...)
	if resp.Diagnostics.HasError() {
		return
	}

	readTimeout, diags := timeoutsValue.Read(ctx, helper.DefaultReadTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Create context with timeout
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	// Create a new model instance for this connector
	model := r.config.NewModelInstance()

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, model)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Snapshot the secrets already in state. The API response can null them out
	// (see shared.FillNullFields); prior state is the only source we have
	// on refresh, since Read gets no plan.
	s := r.config.GetSchema()
	secrets := shared.SensitiveStringAttrNames(s)
	priorSecrets := shared.CaptureFields(model, secrets)
	// Same for defaulted attributes the backend drops when their gating
	// condition is unmet: nulling them in state would plan the Default back
	// every run.
	priorDefaults := shared.CaptureFields(model, shared.DefaultedAttrNames(s))
	priorForms := shared.CaptureFields(model, r.configuredFormAttrNames())

	// Get ID from model
	id := r.getStringField(model, "ID")
	if id == "" {
		resp.Diagnostics.AddError(
			"Missing Resource ID",
			"The resource ID is missing from state.",
		)
		return
	}

	tflog.Debug(ctx, fmt.Sprintf("Reading %s %s with ID: %s", r.config.GetConnectorType(), r.config.GetConnectorCode(), id))

	// Call the appropriate API based on connector type
	var connectorName string
	var connectorCode string
	var connectorStatus string
	var kcClusterId string
	var responseConfig map[string]any
	var responseTags []string
	var responseChain *[]api.SmtChainItem

	switch r.config.GetConnectorType() {
	case ConnectorTypeSource:
		source, err := r.client.GetSource(ctx, id)
		if err != nil {
			resp.Diagnostics.AddError(
				fmt.Sprintf("Error reading %s source", r.config.GetConnectorCode()),
				fmt.Sprintf("Unable to read source: %s", err),
			)
			return
		}
		if source == nil {
			resp.State.RemoveResource(ctx)
			return
		}
		connectorName = source.Name
		connectorCode = source.Connector
		connectorStatus = source.ConnectorStatus
		kcClusterId = source.KcClusterId
		responseConfig = source.Config
		responseTags = source.Tags
		responseChain = source.SmtChain

	case ConnectorTypeDestination:
		destination, err := r.client.GetDestination(ctx, id)
		if err != nil {
			resp.Diagnostics.AddError(
				fmt.Sprintf("Error reading %s destination", r.config.GetConnectorCode()),
				fmt.Sprintf("Unable to read destination: %s", err),
			)
			return
		}
		if destination == nil {
			resp.State.RemoveResource(ctx)
			return
		}
		connectorName = destination.Name
		connectorCode = destination.Connector
		connectorStatus = destination.ConnectorStatus
		kcClusterId = destination.KcClusterId
		responseConfig = destination.Config
		responseTags = destination.Tags
		responseChain = destination.SmtChain
	}

	// Update model with response data
	priorTags := r.getStringSliceField(ctx, model, "Tags")
	r.setStringField(model, "Name", connectorName)
	r.setStringField(model, "Connector", connectorCode)
	r.setStringField(model, "ConnectorStatus", connectorStatus)
	r.setStringField(model, "KcClusterId", kcClusterId)
	r.setStringSliceField(model, "Tags", normalizeTagsResponse(priorTags, responseTags))
	configuredExtra := extraConfigOf(model)
	r.configMapToModel(ctx, responseConfig, model)
	setExtraConfig(model, refreshExtraConfig(configuredExtra, responseConfig))
	shared.FillNullFields(model, priorSecrets)
	shared.FillNullFields(model, priorDefaults)
	if r.keepsConfiguredForm() {
		recorded, diags := req.Private.GetKey(ctx, configuredFormKey)
		resp.Diagnostics.Append(diags...)
		kept, err := restoreConfiguredForms(model, priorForms, recorded)
		if err != nil {
			resp.Diagnostics.AddError(fmt.Sprintf("Error reading %s %s", r.config.GetConnectorType(), r.config.GetConnectorCode()), err.Error())
			return
		}
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, configuredFormKey, kept)...)
	}

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
	resp.Diagnostics.Append(r.readSmtChain(ctx, req.State.GetAttribute, &resp.State, responseChain)...)
}

// Update updates the connector resource.
func (r *BaseConnectorResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Resource",
			"Expected configured API client. Please report this issue to the provider developers.",
		)
		return
	}

	// Get timeout from config
	var timeoutsValue timeouts.Value
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("timeouts"), &timeoutsValue)...)
	if resp.Diagnostics.HasError() {
		return
	}

	updateTimeout, diags := timeoutsValue.Update(ctx, helper.DefaultUpdateTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Create context with timeout
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()

	// Create a new model instance for this connector
	model := r.config.NewModelInstance()

	// Read Terraform plan data into the model
	resp.Diagnostics.Append(req.Plan.Get(ctx, model)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Capture user-supplied secrets before the API echo can overwrite them, and
	// the defaulted attributes the backend may drop (see shared.DefaultedAttrNames).
	s := r.config.GetSchema()
	secrets := shared.SensitiveStringAttrNames(s)
	plannedSecrets := shared.CaptureFields(model, secrets)
	ctx = withSentSecrets(ctx, plannedSecrets)
	plannedDefaults := shared.CaptureFields(model, shared.DefaultedAttrNames(s))
	plannedForms := shared.CaptureFields(model, r.configuredFormAttrNames())

	// Get ID and name from model
	id := r.getStringField(model, "ID")
	if id == "" {
		resp.Diagnostics.AddError(
			"Missing Resource ID",
			"Cannot update resource: ID is missing from state.",
		)
		return
	}
	name := r.getStringField(model, "Name")

	// Convert model to config map using field mappings
	configMap, err := r.modelToConfigMap(ctx, model)
	if err != nil {
		resp.Diagnostics.AddError(
			fmt.Sprintf("Error updating %s %s", r.config.GetConnectorType(), r.config.GetConnectorCode()),
			fmt.Sprintf("Unable to marshal configuration: %s", err),
		)
		return
	}

	if filter, ok := r.config.(ConnectorConfigRequestFilter); ok {
		prior := r.config.NewModelInstance()
		resp.Diagnostics.Append(req.State.Get(ctx, prior)...)
		if resp.Diagnostics.HasError() {
			return
		}
		filter.FilterRequestConfig(configMap, model, prior)
	}
	resp.Diagnostics.Append(r.clearDroppedExtraConfig(ctx, configMap, req.State)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, plannedChain, smtChain, diags := r.smtChainRequest(ctx, req.Plan.GetAttribute, req.State.GetAttribute)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Debug(ctx, fmt.Sprintf("Updating %s %s with ID: %s", r.config.GetConnectorType(), r.config.GetConnectorCode(), id))

	// Call the appropriate API based on connector type
	var connectorName string
	var connectorCode string
	var connectorStatus string
	var responseConfig map[string]any

	kcClusterId := r.getStringField(model, "KcClusterId")
	tags := r.getStringSliceField(ctx, model, "Tags")
	var responseTags []string
	var responseChain *[]api.SmtChainItem

	switch r.config.GetConnectorType() {
	case ConnectorTypeSource:
		source, err := r.client.UpdateSource(ctx, id, api.Source{
			Name:        name,
			Connector:   r.config.GetConnectorCode(),
			Config:      configMap,
			KcClusterId: kcClusterId,
			Tags:        tags,
			SmtChain:    smtChain,
		})
		if err != nil {
			r.addSaveError(&resp.Diagnostics, fmt.Sprintf("Error updating %s source", r.config.GetConnectorCode()), "Unable to update source", err)
			return
		}
		connectorName = source.Name
		connectorCode = source.Connector
		connectorStatus = source.ConnectorStatus
		responseConfig = source.Config
		responseTags = source.Tags
		responseChain = source.SmtChain
		addConnectionWarning(ctx, &resp.Diagnostics, source)

	case ConnectorTypeDestination:
		destination, err := r.client.UpdateDestination(ctx, id, api.Destination{
			Name:        name,
			Connector:   r.config.GetConnectorCode(),
			Config:      configMap,
			KcClusterId: kcClusterId,
			Tags:        tags,
			SmtChain:    smtChain,
		})
		if err != nil {
			resp.Diagnostics.AddError(
				fmt.Sprintf("Error updating %s destination", r.config.GetConnectorCode()),
				fmt.Sprintf("Unable to update destination: %s", err),
			)
			return
		}
		connectorName = destination.Name
		connectorCode = destination.Connector
		connectorStatus = destination.ConnectorStatus
		responseConfig = destination.Config
		responseTags = destination.Tags
		responseChain = destination.SmtChain
	}

	// Update model with response data.
	r.setStringField(model, "Name", connectorName)
	r.setStringField(model, "Connector", connectorCode)
	r.setStringSliceField(model, "Tags", normalizeTagsResponse(tags, responseTags))
	r.configMapToModel(ctx, responseConfig, model)
	shared.PreserveKnownFields(model, plannedSecrets)
	shared.FillNullFields(model, plannedDefaults)
	if r.keepsConfiguredForm() {
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, configuredFormKey, keepConfiguredForms(model, plannedForms))...)
	}

	// connector_status handling on Update.
	//
	// The PUT response (sent with wait=false) reports the transient
	// desired_state "Pending Update", while for an in-place update the plan
	// carries the prior KNOWN status ("Active"/"Unassigned") — Terraform copies
	// the prior state value for a computed attribute that isn't being changed.
	// Writing the transient response value would make the applied value differ
	// from the planned value, which Terraform rejects with "Provider produced
	// inconsistent result after apply: .connector_status was Active but now
	// Pending Update". So when the plan value is known we keep it (the model
	// already holds it from req.Plan.Get) and let Read refresh the real status
	// once the reconciler settles the connector back to Active.
	//
	// If the plan value is unknown/null (a computed value with no prior state),
	// we must write a concrete value or the framework rejects the unknown left
	// in state — use the response value, which is always known.
	var plannedStatus types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("connector_status"), &plannedStatus)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plannedStatus.IsUnknown() || plannedStatus.IsNull() {
		r.setStringField(model, "ConnectorStatus", connectorStatus)
	}

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, model)...)
	resp.Diagnostics.Append(r.setSmtChainApplied(ctx, &resp.State, plannedChain, responseChain)...)
}

// Delete deletes the connector resource.
func (r *BaseConnectorResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Resource",
			"Expected configured API client. Please report this issue to the provider developers.",
		)
		return
	}

	// Get timeout from config
	var timeoutsValue timeouts.Value
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("timeouts"), &timeoutsValue)...)
	if resp.Diagnostics.HasError() {
		return
	}

	deleteTimeout, diags := timeoutsValue.Delete(ctx, helper.DefaultDeleteTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Create context with timeout
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()

	// Create a new model instance for this connector
	model := r.config.NewModelInstance()

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, model)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Get ID from model
	id := r.getStringField(model, "ID")
	if id == "" {
		resp.Diagnostics.AddError(
			"Missing Resource ID",
			"Cannot delete resource: ID is missing from state.",
		)
		return
	}

	tflog.Debug(ctx, fmt.Sprintf("Deleting %s %s with ID: %s", r.config.GetConnectorType(), r.config.GetConnectorCode(), id))

	// Call the appropriate API based on connector type
	switch r.config.GetConnectorType() {
	case ConnectorTypeSource:
		err := r.client.DeleteSource(ctx, id)
		if err != nil {
			resp.Diagnostics.AddError(
				fmt.Sprintf("Error deleting %s source", r.config.GetConnectorCode()),
				fmt.Sprintf("Unable to delete source: %s", err),
			)
			return
		}

	case ConnectorTypeDestination:
		err := r.client.DeleteDestination(ctx, id)
		if err != nil {
			resp.Diagnostics.AddError(
				fmt.Sprintf("Error deleting %s destination", r.config.GetConnectorCode()),
				fmt.Sprintf("Unable to delete destination: %s", err),
			)
			return
		}
	}
}

// ImportState imports an existing resource by ID.
func (r *BaseConnectorResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// modelToConfigMap converts a model struct to a config map using the field mappings.
// It uses reflection to read values from the model and maps them to API field names.
func (r *BaseConnectorResource) modelToConfigMap(ctx context.Context, model any) (map[string]any, error) {
	configMap, err := shared.ModelToConfigMap(ctx, model, r.config.GetFieldMappings(), r.extractValueHook())
	if err != nil {
		return nil, err
	}

	// Post-process JSON string fields (double-encoding for nested map types)
	jsonStringFields := r.getJSONStringFields()
	if len(jsonStringFields) > 0 {
		mappings := r.config.GetFieldMappings()
		for tfAttr, apiField := range mappings {
			apiValue := configMap[apiField]
			if apiValue != nil && r.isJSONStringField(tfAttr, jsonStringFields) {
				if mapVal, isMap := apiValue.(map[string]map[string]any); isMap {
					stringifiedMap := make(map[string]string)
					for key, innerMap := range mapVal {
						innerBytes, jsonErr := json.Marshal(innerMap)
						if jsonErr != nil {
							tflog.Warn(ctx, fmt.Sprintf("Failed to serialize inner map for %s.%s to JSON: %s", tfAttr, key, jsonErr))
							continue
						}
						stringifiedMap[key] = string(innerBytes)
					}
					jsonBytes, jsonErr := json.Marshal(stringifiedMap)
					if jsonErr != nil {
						tflog.Warn(ctx, fmt.Sprintf("Failed to serialize %s to JSON: %s", tfAttr, jsonErr))
					} else {
						configMap[apiField] = string(jsonBytes)
					}
				}
			}
		}
	}

	if err := r.addExtraConfig(configMap, model); err != nil {
		return nil, err
	}

	return configMap, nil
}

// getJSONStringFields returns the list of fields that should be JSON-stringified.
func (r *BaseConnectorResource) getJSONStringFields() []string {
	if cfg, ok := r.config.(ConnectorConfigWithJSONStringFields); ok {
		return cfg.GetJSONStringFields()
	}
	return nil
}

// isJSONStringField checks if a field is in the JSON string fields list.
func (r *BaseConnectorResource) isJSONStringField(fieldName string, jsonStringFields []string) bool {
	for _, f := range jsonStringFields {
		if f == fieldName {
			return true
		}
	}
	return false
}

// configMapToModel updates a model struct from a config map using the field mappings.
func (r *BaseConnectorResource) configMapToModel(ctx context.Context, cfg map[string]any, model any) {
	if decoder, ok := r.config.(ConnectorConfigResponseDecoder); ok {
		decoder.DecodeResponseConfig(cfg)
	}
	shared.ConfigMapToModel(ctx, cfg, model, r.config.GetFieldMappings(), r.setValueHook())
}

// extractValueHook returns a hook for shared.ExtractTerraformValue that handles
// connector-specific types: jsontypes.Normalized, map[string]types.String,
// and map[string]struct (nested map types).
func (r *BaseConnectorResource) extractValueHook() shared.ExtractValueFunc {
	return func(ctx context.Context, fieldValue reflect.Value) (any, bool) {
		// Handle jsontypes.Normalized
		if v, ok := fieldValue.Interface().(jsontypes.Normalized); ok {
			if v.IsNull() || v.IsUnknown() {
				return nil, true
			}
			return v.ValueString(), true
		}

		// Handle map types
		if fieldValue.Kind() == reflect.Map {
			mapType := fieldValue.Type()
			if mapType.Key().Kind() == reflect.String {
				if fieldValue.IsNil() {
					return nil, true
				}

				// map[string]types.String
				if mapType.Elem() == reflect.TypeOf(types.String{}) {
					result := make(map[string]string)
					iter := fieldValue.MapRange()
					for iter.Next() {
						key := iter.Key().String()
						value := iter.Value().Interface().(types.String)
						if !value.IsNull() && !value.IsUnknown() {
							result[key] = value.ValueString()
						}
					}
					return result, true
				}

				// map[string]struct (nested map type)
				if mapType.Elem().Kind() == reflect.Struct {
					result := make(map[string]map[string]any)
					iter := fieldValue.MapRange()
					for iter.Next() {
						key := iter.Key().String()
						structValue := iter.Value()
						nestedMap := r.extractNestedStruct(ctx, structValue)
						if len(nestedMap) > 0 {
							result[key] = nestedMap
						}
					}
					return result, true
				}
			}
		}

		return nil, false // not handled
	}
}

// setValueHook returns a hook for shared.SetTerraformValue that handles
// connector-specific types: jsontypes.Normalized, map[string]types.String,
// and map[string]struct (nested map types).
func (r *BaseConnectorResource) setValueHook() shared.SetValueFunc {
	return func(ctx context.Context, cfg map[string]any, apiField string, fieldValue reflect.Value) bool {
		fieldType := fieldValue.Type()

		// Handle jsontypes.Normalized
		if fieldType == reflect.TypeOf(jsontypes.Normalized{}) {
			if val, ok := cfg[apiField]; ok && val != nil {
				if strVal, ok := val.(string); ok {
					fieldValue.Set(reflect.ValueOf(jsontypes.NewNormalizedValue(strVal)))
				} else {
					fieldValue.Set(reflect.ValueOf(jsontypes.NewNormalizedNull()))
				}
			} else {
				fieldValue.Set(reflect.ValueOf(jsontypes.NewNormalizedNull()))
			}
			return true
		}

		// Handle map types
		if fieldType.Kind() == reflect.Map && fieldType.Key().Kind() == reflect.String {
			// map[string]types.String
			if fieldType.Elem() == reflect.TypeOf(types.String{}) {
				tfVal := helper.GetTfCfgMapString(ctx, cfg, apiField)
				if tfVal != nil {
					fieldValue.Set(reflect.ValueOf(tfVal))
				} else {
					fieldValue.Set(reflect.Zero(fieldType))
				}
				return true
			}

			// map[string]struct (nested map type)
			if fieldType.Elem().Kind() == reflect.Struct {
				r.setNestedMapValue(ctx, cfg, apiField, fieldValue)
				return true
			}
		}

		return false // not handled
	}
}

// extractNestedStruct extracts a struct's fields into a map using tfsdk tags.
func (r *BaseConnectorResource) extractNestedStruct(ctx context.Context, structValue reflect.Value) map[string]any {
	result := make(map[string]any)
	t := structValue.Type()

	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		tag := field.Tag.Get("tfsdk")
		if tag == "" || tag == "-" {
			continue
		}

		fieldVal := structValue.Field(i)
		// Extract the value based on its type
		switch v := fieldVal.Interface().(type) {
		case types.String:
			if !v.IsNull() && !v.IsUnknown() {
				result[tag] = v.ValueString()
			}
		case types.Int64:
			if !v.IsNull() && !v.IsUnknown() {
				result[tag] = v.ValueInt64()
			}
		case types.Bool:
			if !v.IsNull() && !v.IsUnknown() {
				result[tag] = v.ValueBool()
			}
		case types.Float64:
			if !v.IsNull() && !v.IsUnknown() {
				result[tag] = v.ValueFloat64()
			}
		default:
			tflog.Debug(ctx, fmt.Sprintf("Unsupported nested field type: %T for field %s", v, tag))
		}
	}

	return result
}

// Note: setTerraformValue is now handled by shared.SetTerraformValue + setValueHook().

// setNestedMapValue sets a map[string]struct field from a config map value.
func (r *BaseConnectorResource) setNestedMapValue(ctx context.Context, cfg map[string]any, apiField string, fieldValue reflect.Value) {
	// Get the value from the config
	val, ok := cfg[apiField]
	if !ok || val == nil {
		fieldValue.Set(reflect.Zero(fieldValue.Type()))
		return
	}

	// The API response could be a map[string]any OR a JSON string (for textarea control fields)
	var apiMap map[string]any

	switch v := val.(type) {
	case map[string]any:
		apiMap = v
	case string:
		// Try to parse as JSON string (backend stores some nested maps as JSON strings)
		if v == "" {
			fieldValue.Set(reflect.Zero(fieldValue.Type()))
			return
		}
		if err := json.Unmarshal([]byte(v), &apiMap); err != nil {
			tflog.Debug(ctx, fmt.Sprintf("Failed to parse JSON string for nested field '%s': %s", apiField, err))
			fieldValue.Set(reflect.Zero(fieldValue.Type()))
			return
		}
	default:
		tflog.Debug(ctx, fmt.Sprintf("Expected map[string]any or JSON string for nested field '%s', got %T", apiField, val))
		fieldValue.Set(reflect.Zero(fieldValue.Type()))
		return
	}

	if apiMap == nil {
		fieldValue.Set(reflect.Zero(fieldValue.Type()))
		return
	}

	// An explicit `{}` clears the mapping and has to round-trip as an empty map.
	// Collapsing it to null makes Terraform reject the apply with
	// "was cty.MapValEmpty(...), but now null".
	if len(apiMap) == 0 {
		fieldValue.Set(reflect.MakeMap(fieldValue.Type()))
		return
	}

	// Create a new map of the correct type
	elemType := fieldValue.Type().Elem()
	newMap := reflect.MakeMap(fieldValue.Type())

	for key, itemValue := range apiMap {
		// Each item could be a map[string]any or a JSON string (double-encoded format)
		// The API returns: {"topic":"{\"key\":\"value\"}"} (inner values are JSON strings)
		var itemMap map[string]any
		switch v := itemValue.(type) {
		case map[string]any:
			itemMap = v
		case string:
			// Try to parse as JSON string (double-encoded format)
			if v == "" {
				continue
			}
			if err := json.Unmarshal([]byte(v), &itemMap); err != nil {
				tflog.Debug(ctx, fmt.Sprintf("Failed to parse JSON string for nested item '%s': %s", key, err))
				continue
			}
		default:
			tflog.Debug(ctx, fmt.Sprintf("Expected map[string]any or JSON string for nested item '%s', got %T", key, itemValue))
			continue
		}

		// Create a new instance of the struct
		newStruct := reflect.New(elemType).Elem()
		r.setNestedStructFields(ctx, itemMap, newStruct)
		newMap.SetMapIndex(reflect.ValueOf(key), newStruct)
	}

	fieldValue.Set(newMap)
}

// setNestedStructFields sets fields on a struct from a map using tfsdk tags.
func (r *BaseConnectorResource) setNestedStructFields(ctx context.Context, itemMap map[string]any, structValue reflect.Value) {
	t := structValue.Type()

	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		tag := field.Tag.Get("tfsdk")
		if tag == "" || tag == "-" {
			continue
		}

		fieldVal := structValue.Field(i)
		if !fieldVal.CanSet() {
			continue
		}

		// Get the value from the map
		val, ok := itemMap[tag]
		if !ok || val == nil {
			// Set null value based on type
			switch fieldVal.Type() {
			case reflect.TypeOf(types.String{}):
				fieldVal.Set(reflect.ValueOf(types.StringNull()))
			case reflect.TypeOf(types.Int64{}):
				fieldVal.Set(reflect.ValueOf(types.Int64Null()))
			case reflect.TypeOf(types.Bool{}):
				fieldVal.Set(reflect.ValueOf(types.BoolNull()))
			case reflect.TypeOf(types.Float64{}):
				fieldVal.Set(reflect.ValueOf(types.Float64Null()))
			}
			continue
		}

		// Set the value based on the field type
		switch fieldVal.Type() {
		case reflect.TypeOf(types.String{}):
			if strVal, ok := val.(string); ok {
				fieldVal.Set(reflect.ValueOf(types.StringValue(strVal)))
			} else {
				fieldVal.Set(reflect.ValueOf(types.StringNull()))
			}
		case reflect.TypeOf(types.Int64{}):
			switch v := val.(type) {
			case float64:
				fieldVal.Set(reflect.ValueOf(types.Int64Value(int64(v))))
			case int64:
				fieldVal.Set(reflect.ValueOf(types.Int64Value(v)))
			case int:
				fieldVal.Set(reflect.ValueOf(types.Int64Value(int64(v))))
			default:
				fieldVal.Set(reflect.ValueOf(types.Int64Null()))
			}
		case reflect.TypeOf(types.Bool{}):
			if boolVal, ok := val.(bool); ok {
				fieldVal.Set(reflect.ValueOf(types.BoolValue(boolVal)))
			} else {
				fieldVal.Set(reflect.ValueOf(types.BoolNull()))
			}
		case reflect.TypeOf(types.Float64{}):
			if floatVal, ok := val.(float64); ok {
				fieldVal.Set(reflect.ValueOf(types.Float64Value(floatVal)))
			} else {
				fieldVal.Set(reflect.ValueOf(types.Float64Null()))
			}
		default:
			tflog.Debug(ctx, fmt.Sprintf("Unsupported nested field type: %s for field %s", fieldVal.Type(), tag))
		}
	}
}

func (r *BaseConnectorResource) getStringField(model any, fieldName string) string {
	return shared.GetStringField(model, fieldName)
}

func (r *BaseConnectorResource) setStringField(model any, fieldName string, value string) {
	shared.SetStringField(model, fieldName, value)
}

func (r *BaseConnectorResource) getStringSliceField(ctx context.Context, model any, fieldName string) []string {
	return shared.GetStringSliceField(ctx, model, fieldName)
}

func (r *BaseConnectorResource) setStringSliceField(model any, fieldName string, values []string) {
	shared.SetStringSliceField(model, fieldName, values)
}

// normalizeTagsResponse reconciles user intent with the server response for
// the `tags` attribute. Backend uses `omitempty`, so "no tags" comes back as
// nil, not empty array. When the user explicitly sent `tags = []`, treat a
// nil server response as the equivalent empty slice so state ends up as an
// empty (but non-null) Set — otherwise Terraform sees plan=`[]`, state=Null
// and loops on diff every time.
func normalizeTagsResponse(userTags, serverTags []string) []string {
	if userTags != nil && serverTags == nil {
		return []string{}
	}
	return serverTags
}

func (r *BaseConnectorResource) keepsConfiguredForm() bool {
	_, ok := r.config.(ConnectorConfigKeepsConfiguredForm)
	return ok
}

// configuredFormAttrNames lists the attributes whose configured spelling is
// kept over a normalized echo.
func (r *BaseConnectorResource) configuredFormAttrNames() []string {
	if keeps, ok := r.config.(ConnectorConfigKeepsConfiguredForm); ok {
		return keeps.ConfiguredFormFields()
	}
	return nil
}

// keepConfiguredForms restores each planned value the backend echoed in a
// different, normalized form (null included: an empty value it drops), and
// returns those echoes as private state.
func keepConfiguredForms(model any, planned map[string]attr.Value) []byte {
	echoed := shared.CaptureFields(model, slices.Collect(maps.Keys(planned)))
	recorded := map[string]string{}
	kept := map[string]attr.Value{}
	for name, want := range planned {
		got := echoed[name]
		if want == nil || got == nil || want.IsNull() || want.IsUnknown() || got.IsUnknown() || want.Equal(got) {
			continue
		}
		recorded[name] = got.String()
		kept[name] = want
	}
	shared.PreserveKnownFields(model, kept)
	return encodeConfiguredForms(recorded)
}

// restoreConfiguredForms keeps the prior configured spelling while the API
// still echoes the normalized value recorded for it, and forgets a record the
// API no longer matches.
func restoreConfiguredForms(model any, prior map[string]attr.Value, private []byte) ([]byte, error) {
	recorded := map[string]string{}
	if len(private) > 0 {
		if err := json.Unmarshal(private, &recorded); err != nil {
			return nil, fmt.Errorf("restoreConfiguredForms: private state %q is not a JSON object: %w", configuredFormKey, err)
		}
	}
	echoed := shared.CaptureFields(model, slices.Collect(maps.Keys(recorded)))
	kept := map[string]attr.Value{}
	for name, echo := range recorded {
		if got := echoed[name]; got == nil || got.String() != echo || prior[name] == nil {
			delete(recorded, name)
			continue
		}
		kept[name] = prior[name]
	}
	shared.PreserveKnownFields(model, kept)
	return encodeConfiguredForms(recorded), nil
}

// encodeConfiguredForms returns nil for no records, which removes the key.
func encodeConfiguredForms(recorded map[string]string) []byte {
	if len(recorded) == 0 {
		return nil
	}
	data, _ := json.Marshal(recorded)
	return data
}

// addSaveError puts each message of a refused save on the attribute it names,
// when the backend names a mapped field for every one; otherwise it reports the
// whole error. A field a deprecated alias shares goes to the canonical
// attribute, and each message keeps the full error for its request ID.
func (r *BaseConnectorResource) addSaveError(diags *diag.Diagnostics, summary, prefix string, err error) {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) && len(apiErr.Fields) > 0 {
		mappings := r.config.GetFieldMappings()
		attributes := r.config.GetSchema().Attributes
		deprecated := func(name string) bool {
			return attributes[name] != nil && attributes[name].GetDeprecationMessage() != ""
		}
		owners := map[string]string{}
		for _, name := range slices.Sorted(maps.Keys(mappings)) {
			if owner, taken := owners[mappings[name]]; !taken || (deprecated(owner) && !deprecated(name)) {
				owners[mappings[name]] = name
			}
		}
		var attributed diag.Diagnostics
		for _, field := range apiErr.Fields {
			name, ok := owners[field.Field]
			if !ok {
				attributed = nil
				break
			}
			attributed.AddAttributeError(path.Root(name), summary, fmt.Sprintf("%s\n\n%s: %s", field.Message, prefix, err))
		}
		if attributed != nil {
			diags.Append(attributed...)
			return
		}
	}
	diags.AddError(summary, fmt.Sprintf("%s: %s", prefix, err))
}

func addConnectionWarning(ctx context.Context, diags *diag.Diagnostics, source *api.Source) {
	if source.ConnectionWarning != "" {
		diags.AddWarning("Source saved with a connection warning", api.MaskSentSecrets(ctx, source.ConnectionWarning))
	}
}

// unknownValue is the typed unknown for a top-level attribute.
func unknownValue(ctx context.Context, attribute schema.Attribute) (attr.Value, error) {
	return typedValue(ctx, attribute, tftypes.UnknownValue)
}

// nullValue is the typed null for a top-level attribute.
func nullValue(ctx context.Context, attribute schema.Attribute) (attr.Value, error) {
	return typedValue(ctx, attribute, nil)
}

func typedValue(ctx context.Context, attribute schema.Attribute, raw any) (attr.Value, error) {
	if attribute == nil {
		return nil, errors.New("the attribute is not in the schema")
	}
	t := attribute.GetType()
	return t.ValueFromTerraform(ctx, tftypes.NewValue(t.TerraformType(ctx), raw))
}

// withSentSecrets names the plan's Sensitive values on ctx, so an error that
// quotes one back masks it whatever its API field is called.
func withSentSecrets(ctx context.Context, secrets map[string]attr.Value) context.Context {
	var values []string
	for _, value := range secrets {
		if s, ok := value.(types.String); ok && !s.IsNull() && !s.IsUnknown() {
			values = append(values, s.ValueString())
		}
	}
	if extra, ok := secrets[extraConfigAttr].(types.String); ok {
		values = append(values, extraConfigStrings(extra)...)
	}
	return api.WithSentSecrets(ctx, values...)
}
