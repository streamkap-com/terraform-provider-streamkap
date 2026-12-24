package destination

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/streamkap-com/terraform-provider-streamkap/internal/generated"
	"github.com/streamkap-com/terraform-provider-streamkap/internal/resource/shared"
)

func TestS3EnvelopeKeepsConfiguredChoiceWhenFormatterDisablesWrapping(t *testing.T) {
	const setting = "format.output.envelope.user.defined"
	const effective = "format.output.envelope"
	mappings := (&S3Config{}).GetFieldMappings()
	for _, choice := range []bool{false, true} {
		plan := generated.DestinationS3Model{FormatOutputEnvelope: types.BoolValue(choice)}
		sent, err := shared.ModelToConfigMap(t.Context(), &plan, mappings, nil)
		if err != nil {
			t.Fatal(err)
		}
		if sent[setting] != choice {
			t.Fatalf("sent %v for the envelope setting, want %v", sent[setting], choice)
		}
		if _, ok := sent[effective]; ok {
			t.Fatal("sent the derived envelope value")
		}
		var state generated.DestinationS3Model
		response := map[string]any{setting: choice, effective: false}
		shared.ConfigMapToModel(t.Context(), response, &state, mappings, nil)
		if !state.FormatOutputEnvelope.Equal(plan.FormatOutputEnvelope) {
			t.Fatalf("read back %v, want %v", state.FormatOutputEnvelope, choice)
		}
	}
}
