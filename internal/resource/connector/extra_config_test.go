package connector

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/attr"

	"github.com/streamkap-com/terraform-provider-streamkap/internal/api"
)

// extra_config is Sensitive as a whole: a value under a setting name that does
// not look like a credential must still be masked where an API error or a
// debug log repeats it.
func TestExtraConfigValuesAreMaskedAsSentSecrets(t *testing.T) {
	extra := jsontypes.NewNormalizedValue(`{"database.url":"jdbc:sqlserver://h;password=hunter2","nested":{"list":["s3cret-token"]},"poll.interval.ms":250}`)
	ctx := withSentSecrets(context.Background(), map[string]attr.Value{extraConfigAttr: extra})

	shown := api.MaskSentSecrets(ctx, `Invalid value jdbc:sqlserver://h;password=hunter2 for database.url; token s3cret-token rejected; interval 250`)
	if strings.Contains(shown, "hunter2") || strings.Contains(shown, "s3cret-token") {
		t.Errorf("extra_config values leaked: %s", shown)
	}
	if !strings.Contains(shown, "database.url") || !strings.Contains(shown, "250") {
		t.Errorf("setting names and non-string values must stay readable: %s", shown)
	}
}
