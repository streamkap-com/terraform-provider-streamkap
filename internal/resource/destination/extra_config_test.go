package destination

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/streamkap-com/terraform-provider-streamkap/internal/api"
)

// destinationAPI stands in for the Streamkap API: it records the settings
// lookup and the config a create sent.
type destinationAPI struct {
	api.StreamkapAPI
	askedEntity string
	sent        map[string]any
}

func (f *destinationAPI) ConnectorSettings(_ context.Context, entity, _ string) (map[string]api.ConnectorSetting, error) {
	f.askedEntity = entity
	return map[string]api.ConnectorSetting{"variant.only.setting": {UserDefined: true}}, nil
}

func (f *destinationAPI) CreateDestination(_ context.Context, destination api.Destination) (*api.Destination, error) {
	f.sent = destination.Config
	return &api.Destination{ID: "destination-1", Name: destination.Name, Connector: destination.Connector}, nil
}

// A destination takes extra_config the way a source does: its keys are checked
// against the destination settings of the service, and sent beside the typed ones.
func TestDestinationExtraConfigIsCheckedAndSent(t *testing.T) {
	ctx := context.Background()
	fake := &destinationAPI{}
	res := NewPostgreSQLResource()
	var configured resource.ConfigureResponse
	res.(resource.ResourceWithConfigure).Configure(ctx, resource.ConfigureRequest{ProviderData: api.StreamkapAPI(fake)}, &configured)
	var schemaResp resource.SchemaResponse
	res.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	objType := schemaResp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	raw := func(extra string) tftypes.Value {
		values := map[string]tftypes.Value{}
		for name, attrType := range objType.AttributeTypes {
			values[name] = tftypes.NewValue(attrType, nil)
		}
		for name, value := range map[string]string{"name": "pg", "database_hostname": "pg.example.com", "extra_config": extra} {
			values[name] = tftypes.NewValue(tftypes.String, value)
		}
		return tftypes.NewValue(objType, values)
	}

	misspelt := raw(`{"variant.only.seting":true}`)
	planResp := resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: schemaResp.Schema, Raw: misspelt}}
	res.(resource.ResourceWithModifyPlan).ModifyPlan(ctx, resource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: schemaResp.Schema, Raw: misspelt},
		Plan:   tfsdk.Plan{Schema: schemaResp.Schema, Raw: misspelt},
		State:  tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(objType, nil)},
	}, &planResp)
	if fake.askedEntity != "destinations" {
		t.Errorf("the plan must read the destination settings, asked for %q", fake.askedEntity)
	}
	if !planResp.Diagnostics.HasError() || !strings.Contains(planResp.Diagnostics.Errors()[0].Detail(), "not a setting your Streamkap service accepts") {
		t.Fatalf("a misspelt key must fail the plan, got %v", planResp.Diagnostics)
	}

	plan := raw(`{"variant.only.setting":true}`)
	createResp := resource.CreateResponse{State: tfsdk.State{Schema: schemaResp.Schema, Raw: plan}}
	res.Create(ctx, resource.CreateRequest{
		Config: tfsdk.Config{Schema: schemaResp.Schema, Raw: plan},
		Plan:   tfsdk.Plan{Schema: schemaResp.Schema, Raw: plan},
	}, &createResp)
	if createResp.Diagnostics.HasError() {
		t.Fatalf("create: %v", createResp.Diagnostics)
	}
	if got := fake.sent["variant.only.setting"]; got != true {
		t.Errorf("the extra setting must reach the API, got %#v", got)
	}
	if got := fake.sent["database.hostname.user.defined"]; got != "pg.example.com" {
		t.Errorf("the typed setting must still be sent, got %#v", got)
	}
}
