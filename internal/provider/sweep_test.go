//go:build sweep

package provider

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/streamkap-com/terraform-provider-streamkap/internal/api"
)

func init() {
	// Dependencies run before the sweeper that lists them. Pipelines go first: the backend refuses to
	// delete a source, destination or transform a pipeline still uses.
	resource.AddTestSweepers("streamkap_pipeline", &resource.Sweeper{
		Name: "streamkap_pipeline",
		F:    sweepPipelines,
	})

	resource.AddTestSweepers("streamkap_source", &resource.Sweeper{
		Name:         "streamkap_source",
		F:            sweepSources,
		Dependencies: []string{"streamkap_pipeline"},
	})

	resource.AddTestSweepers("streamkap_destination", &resource.Sweeper{
		Name:         "streamkap_destination",
		F:            sweepDestinations,
		Dependencies: []string{"streamkap_pipeline"},
	})

	resource.AddTestSweepers("streamkap_transform", &resource.Sweeper{
		Name:         "streamkap_transform",
		F:            sweepTransforms,
		Dependencies: []string{"streamkap_pipeline"},
	})

	resource.AddTestSweepers("streamkap_kafka_user", &resource.Sweeper{
		Name: "streamkap_kafka_user",
		F:    sweepKafkaUsers,
	})

	resource.AddTestSweepers("streamkap_client_credential", &resource.Sweeper{
		Name: "streamkap_client_credential",
		F:    sweepClientCredentials,
	})

	// Tags must run AFTER every entity that can attach a tag. The backend
	// rejects DeleteTag with "Tag is used by N entities" if anything still
	// references it, so we depend on every connector + pipeline sweeper.
	resource.AddTestSweepers("streamkap_tag", &resource.Sweeper{
		Name:         "streamkap_tag",
		F:            sweepTags,
		Dependencies: []string{"streamkap_source", "streamkap_destination", "streamkap_transform", "streamkap_pipeline"},
	})
}

func sweepSources(_ string) error {
	client, err := newSweepClient()
	if err != nil {
		return fmt.Errorf("error creating sweep client: %w", err)
	}

	ctx := context.Background()

	sources, err := client.ListSources(ctx)
	if err != nil {
		return fmt.Errorf("error listing sources: %w", err)
	}

	var errs []error
	for _, source := range sources {
		if isTestResource(source.Name) {
			log.Printf("[INFO] Sweeping source: %s (ID: %s)", source.Name, source.ID)
			if err := client.DeleteSource(ctx, source.ID); err != nil {
				log.Printf("[ERROR] Failed to delete source %s: %v", source.Name, err)
				errs = append(errs, fmt.Errorf("failed to delete source %s: %w", source.Name, err))
			} else {
				log.Printf("[INFO] Successfully deleted source: %s", source.Name)
			}
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors during source sweep: %v", errs)
	}

	return nil
}

func sweepDestinations(_ string) error {
	client, err := newSweepClient()
	if err != nil {
		return fmt.Errorf("error creating sweep client: %w", err)
	}

	ctx := context.Background()

	destinations, err := client.ListDestinations(ctx)
	if err != nil {
		return fmt.Errorf("error listing destinations: %w", err)
	}

	var errs []error
	for _, destination := range destinations {
		if isTestResource(destination.Name) {
			log.Printf("[INFO] Sweeping destination: %s (ID: %s)", destination.Name, destination.ID)
			if err := client.DeleteDestination(ctx, destination.ID); err != nil {
				log.Printf("[ERROR] Failed to delete destination %s: %v", destination.Name, err)
				errs = append(errs, fmt.Errorf("failed to delete destination %s: %w", destination.Name, err))
			} else {
				log.Printf("[INFO] Successfully deleted destination: %s", destination.Name)
			}
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors during destination sweep: %v", errs)
	}

	return nil
}

func sweepTransforms(_ string) error {
	client, err := newSweepClient()
	if err != nil {
		return fmt.Errorf("error creating sweep client: %w", err)
	}

	ctx := context.Background()

	transforms, err := client.ListTransforms(ctx)
	if err != nil {
		return fmt.Errorf("error listing transforms: %w", err)
	}

	var errs []error
	for _, transform := range transforms {
		if isTestResource(transform.Name) {
			log.Printf("[INFO] Sweeping transform: %s (ID: %s)", transform.Name, transform.ID)
			if err := client.DeleteTransform(ctx, transform.ID); err != nil {
				log.Printf("[ERROR] Failed to delete transform %s: %v", transform.Name, err)
				errs = append(errs, fmt.Errorf("failed to delete transform %s: %w", transform.Name, err))
			} else {
				log.Printf("[INFO] Successfully deleted transform: %s", transform.Name)
			}
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors during transform sweep: %v", errs)
	}

	return nil
}

func sweepPipelines(_ string) error {
	client, err := newSweepClient()
	if err != nil {
		return fmt.Errorf("error creating sweep client: %w", err)
	}

	ctx := context.Background()

	pipelines, err := client.ListPipelines(ctx)
	if err != nil {
		return fmt.Errorf("error listing pipelines: %w", err)
	}

	var errs []error
	for _, pipeline := range pipelines {
		// A managed pipeline is an API source's topic delivery: the pipeline API refuses its delete (409), and it
		// goes when its topics are detached.
		if pipeline.Managed {
			continue
		}
		if isTestResource(pipeline.Name) {
			log.Printf("[INFO] Sweeping pipeline: %s (ID: %s)", pipeline.Name, pipeline.ID)
			if err := client.DeletePipeline(ctx, pipeline.ID); err != nil {
				log.Printf("[ERROR] Failed to delete pipeline %s: %v", pipeline.Name, err)
				errs = append(errs, fmt.Errorf("failed to delete pipeline %s: %w", pipeline.Name, err))
			} else {
				log.Printf("[INFO] Successfully deleted pipeline: %s", pipeline.Name)
			}
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors during pipeline sweep: %v", errs)
	}

	return nil
}

func sweepTags(_ string) error {
	client, err := newSweepClient()
	if err != nil {
		return fmt.Errorf("error creating sweep client: %w", err)
	}

	ctx := context.Background()

	tags, err := client.ListTags(ctx, api.TagListFilters{})
	if err != nil {
		return fmt.Errorf("error listing tags: %w", err)
	}

	var errs []error
	for _, tag := range tags {
		if !isTestResource(tag.Name) {
			continue
		}
		// System tags can't be deleted; skip defensively.
		if tag.System {
			continue
		}
		log.Printf("[INFO] Sweeping tag: %s (ID: %s)", tag.Name, tag.ID)
		if err := client.DeleteTag(ctx, tag.ID); err != nil {
			log.Printf("[ERROR] Failed to delete tag %s: %v", tag.Name, err)
			errs = append(errs, fmt.Errorf("failed to delete tag %s: %w", tag.Name, err))
		} else {
			log.Printf("[INFO] Successfully deleted tag: %s", tag.Name)
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors during tag sweep: %v", errs)
	}
	return nil
}

func newSweepClient() (api.StreamkapAPI, error) {
	clientID := os.Getenv("STREAMKAP_CLIENT_ID")
	secret := os.Getenv("STREAMKAP_SECRET")
	host := os.Getenv("STREAMKAP_HOST")

	if clientID == "" || secret == "" {
		return nil, fmt.Errorf("STREAMKAP_CLIENT_ID and STREAMKAP_SECRET must be set")
	}

	if host == "" {
		host = "https://api.streamkap.com"
	}

	client := api.NewClient(&api.Config{BaseURL: host})
	token, err := client.GetAccessToken(context.Background(), clientID, secret)
	if err != nil {
		return nil, fmt.Errorf("failed to get access token: %w", err)
	}
	client.SetToken(token)

	return client, nil
}

// TestMain enables the sweeper functionality
func TestMain(m *testing.M) {
	resource.TestMain(m)
}

// isTestResource checks if a resource name indicates it was created by tests.
//
// `tf-acc-test` / `tf-migration-test` are the prefixes acctestName and the
// migration configs produce today. The `test-` prefixes below cover fixtures
// leaked by older provider versions (and by v2 acceptance runs on `main`),
// which still block sweeps of the sources and destinations they reference —
// the backend refuses to delete a source that is still wired into a pipeline.
func isTestResource(name string) bool {
	prefixes := []string{
		"tf-acc-test",
		"tf-migration-test",
		"test-source-",
		"test-destination-",
		"test-pipeline",
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// No topic sweeper: `streamkap_topic` never creates a topic. Create/Update call
// UpdateTopic (partition count + tags) against a Kafka topic owned by its
// producing source or transform, and Delete only drops the resource from state
// (internal/resource/topic/topic.go). Nothing is leaked, so there is nothing to
// sweep — and topic names are derived from the producer's ID, not from a test
// name, so no prefix match is even possible. Sweeping sources removes their
// topics with them.

func sweepKafkaUsers(_ string) error {
	client, err := newSweepClient()
	if err != nil {
		return fmt.Errorf("error creating sweep client: %w", err)
	}

	ctx := context.Background()

	users, err := client.ListKafkaUsers(ctx)
	if err != nil {
		return fmt.Errorf("error listing kafka users: %w", err)
	}

	var errs []error
	for _, user := range users {
		if isTestResource(user.Username) {
			log.Printf("[INFO] Sweeping kafka user: %s", user.Username)
			if err := client.DeleteKafkaUser(ctx, user.Username); err != nil {
				log.Printf("[ERROR] Failed to delete kafka user %s: %v", user.Username, err)
				errs = append(errs, fmt.Errorf("failed to delete kafka user %s: %w", user.Username, err))
			} else {
				log.Printf("[INFO] Successfully deleted kafka user: %s", user.Username)
			}
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors during kafka user sweep: %v", errs)
	}

	return nil
}

func sweepClientCredentials(_ string) error {
	client, err := newSweepClient()
	if err != nil {
		return fmt.Errorf("error creating sweep client: %w", err)
	}

	ctx := context.Background()

	credentials, err := client.ListClientCredentials(ctx)
	if err != nil {
		return fmt.Errorf("error listing client credentials: %w", err)
	}

	var errs []error
	for _, cred := range credentials {
		// Client credentials have no Name field; use Description as the test resource identifier.
		if isTestResource(cred.Description) {
			log.Printf("[INFO] Sweeping client credential: %s (ID: %s)", cred.Description, cred.ClientID)
			if err := client.DeleteClientCredential(ctx, cred.ClientID); err != nil {
				log.Printf("[ERROR] Failed to delete client credential %s: %v", cred.ClientID, err)
				errs = append(errs, fmt.Errorf("failed to delete client credential %s: %w", cred.ClientID, err))
			} else {
				log.Printf("[INFO] Successfully deleted client credential: %s", cred.ClientID)
			}
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("errors during client credential sweep: %v", errs)
	}

	return nil
}
