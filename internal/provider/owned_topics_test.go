package provider

import (
	"context"
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/streamkap-com/terraform-provider-streamkap/internal/api"
)

// createTopicOwner creates a webhook source and returns its connector name, `source_<id>`.
//
// On a shared workspace the API accepts a new topic name, Kafka ACL or transform input pattern only when it starts
// with the connector name of an entity the workspace owns. The source is created through the API, not in the test
// config, so the v2.2.0 migration tests can use it too: that provider has no webhook source.
func createTopicOwner(t *testing.T) string {
	t.Helper()
	if os.Getenv(resource.EnvTfAcc) == "" {
		t.Skipf("Acceptance tests skipped unless env '%s' set", resource.EnvTfAcc)
	}

	client, err := testAccCheckDestroyClient()
	if err != nil {
		t.Fatalf("creating the API client for the topic owner: %s", err)
	}
	source, err := client.CreateSource(context.Background(), api.Source{
		Name:      acctestName(t, "topic-owner"),
		Connector: "webhook",
		Config: map[string]any{
			"camel.source.camelMessageHeaderKey": "key",
			"topic.include.list.user.defined":    "default_topic",
			"format":                             "json",
		},
	})
	if err != nil {
		t.Fatalf("creating the topic owner source: %s", err)
	}
	t.Cleanup(func() {
		if err := client.DeleteSource(context.Background(), source.ID); err != nil {
			t.Errorf("deleting the topic owner source %s: %s", source.ID, err)
		}
	})
	return "source_" + source.ID
}
