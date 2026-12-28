package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

type StreamkapAPI interface {
	GetAccessToken(ctx context.Context, clientID, secret string) (*Token, error)
	SetToken(token *Token)

	// Connector settings the caller's service accepts
	ConnectorSettings(ctx context.Context, entity, connectorCode string) (map[string]ConnectorSetting, error)

	//Source APIs
	CreateSource(ctx context.Context, reqPayload Source) (*Source, error)
	UpdateSource(ctx context.Context, sourceID string, reqPayload Source) (*Source, error)
	GetSource(ctx context.Context, sourceID string) (*Source, error)
	ListSources(ctx context.Context) ([]Source, error)
	DeleteSource(ctx context.Context, sourceID string) error

	// Destination APIs
	CreateDestination(ctx context.Context, reqPayload Destination) (*Destination, error)
	UpdateDestination(ctx context.Context, destinationID string, reqPayload Destination) (*Destination, error)
	GetDestination(ctx context.Context, destinationID string) (*Destination, error)
	ListDestinations(ctx context.Context) ([]Destination, error)
	DeleteDestination(ctx context.Context, destinationID string) error

	// SMT chain catalog of a "sources" or "destinations" host
	ListSmtCatalog(ctx context.Context, host string) ([]SmtCatalogEntry, error)

	// Pipeline APIs
	CreatePipeline(ctx context.Context, reqPayload Pipeline) (*Pipeline, error)
	UpdatePipeline(ctx context.Context, pipelineID string, reqPayload Pipeline) (*Pipeline, error)
	GetPipeline(ctx context.Context, pipelineID string) (*Pipeline, error)
	ListPipelines(ctx context.Context) ([]Pipeline, error)
	DeletePipeline(ctx context.Context, pipelineID string) error

	// Transform APIs
	CreateTransform(ctx context.Context, reqPayload CreateTransformRequest) (*Transform, error)
	UpdateTransform(ctx context.Context, transformID string, reqPayload UpdateTransformRequest) (*Transform, error)
	GetTransform(ctx context.Context, transformID string) (*Transform, error)
	ListTransforms(ctx context.Context) ([]Transform, error)
	DeleteTransform(ctx context.Context, transformID string) error
	GetTransformImplementationDetails(ctx context.Context, transformID string) (*TransformImplementationDetailsResponse, error)
	UpdateTransformImplementationDetails(ctx context.Context, transformID string, details TransformImplementationDetails) (*TransformImplementationDetails, error)
	DeployTransformPreview(ctx context.Context, transformID string, versionID string, replayWindow string) error
	DeployTransformLive(ctx context.Context, transformID string, versionID string) error
	GetTransformJobStatus(ctx context.Context, transformID string) (*TransformJobStatus, error)

	// Tags APIs
	GetTag(ctx context.Context, TagID string) (*Tag, error)
	ListTags(ctx context.Context, filters TagListFilters) ([]Tag, error)
	CreateTag(ctx context.Context, reqPayload Tag) (*Tag, error)
	UpdateTag(ctx context.Context, tagID string, reqPayload Tag) (*Tag, error)
	DeleteTag(ctx context.Context, tagID string) error

	// Topic APIs
	GetTopic(ctx context.Context, TopicID string) (*Topic, error)
	GetTopicDetailed(ctx context.Context, TopicID string) (*TopicDetailed, error)
	UpdateTopic(ctx context.Context, TopicID string, reqPayload Topic) (*Topic, error)
	DeleteTopic(ctx context.Context, TopicID string) error
	ListTopics(ctx context.Context, params *TopicListParams) (*TopicDetailsResponse, error)
	GetTopicTableMetrics(ctx context.Context, req TopicTableMetricsRequest) (TopicTableMetricsResponse, error)
	AttachTopicDestination(ctx context.Context, topicID, destinationID string) (*TopicDestinationLink, error)
	GetTopicDestination(ctx context.Context, topicID, destinationID string) (*TopicDestinationLink, error)
	DetachTopicDestination(ctx context.Context, topicID, destinationID string) error

	// Kafka User APIs
	CreateKafkaUser(ctx context.Context, reqPayload CreateKafkaUserRequest) (*KafkaUser, error)
	GetKafkaUser(ctx context.Context, username string) (*KafkaUser, error)
	ListKafkaUsers(ctx context.Context) ([]KafkaUser, error)
	UpdateKafkaUser(ctx context.Context, username string, reqPayload UpdateKafkaUserRequest) (*KafkaUser, error)
	DeleteKafkaUser(ctx context.Context, username string) error

	// Client Credential APIs
	CreateClientCredential(ctx context.Context, reqPayload CreateClientCredentialRequest) (*ClientCredential, error)
	UpdateClientCredential(ctx context.Context, clientID string, reqPayload UpdateClientCredentialRequest) (*ClientCredential, error)
	GetClientCredential(ctx context.Context, clientID string) (*ClientCredential, error)
	ListClientCredentials(ctx context.Context) ([]ClientCredential, error)
	DeleteClientCredential(ctx context.Context, clientID string) error

	// Role APIs
	ListRoles(ctx context.Context) ([]Role, error)
}

type APIErrorResponse struct {
	Detail string `json:"detail"`
}

// APIError is a non-2xx response from the Streamkap API. The HTTP status is
// carried next to the body detail instead of being flattened into the message,
// so callers classify on the status (retryable, gone, unauthorized) rather than
// substring-matching prose: matching "429"/"502" against the text retried any
// 400 whose detail happened to contain those digits (e.g. "port 4290 invalid")
// and never retried a 429 whose detail omitted them.
type APIError struct {
	StatusCode int
	Detail     string
	RequestID  string
	// Fields is set when an API-source save is refused and every error names
	// a config field.
	Fields []APIFieldError
	// raw is the error as the API wrote it, before sent secrets were masked
	// out of Detail. Errors are classified on it: a secret that spells part of
	// a transient or not-found phrase must not change the outcome. It holds the
	// secrets Detail masks, so it is never logged, printed, or put into another
	// error's message; read it only through classifiedText.
	raw string
}

// classifiedText is the error text to match phrases against.
func (e *APIError) classifiedText() string {
	if e.raw != "" {
		return e.raw
	}
	return e.Detail
}

// APIFieldError is one entry of the `fields` list sent beside `detail`.
type APIFieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	detail := e.Detail
	if detail == "" {
		detail = http.StatusText(e.StatusCode)
	}
	if e.RequestID != "" {
		return fmt.Sprintf("%s (HTTP %d, request_id=%s)", detail, e.StatusCode, e.RequestID)
	}
	return fmt.Sprintf("%s (HTTP %d)", detail, e.StatusCode)
}

// notFoundDetails are the phrasings the backend uses for a record that is gone
// when it answers with a status other than 404 (it is not consistent across
// endpoints).
var notFoundDetails = []string{
	"not found",
	"does not exist",
	"no such",
}

// isAlreadyExists reports whether Create failed because the backend already
// holds a record with this name.
func isAlreadyExists(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return strings.Contains(apiErr.classifiedText(), "already exists")
	}
	return err != nil && strings.Contains(err.Error(), "already exists")
}

// adoptRefusedError is what every Create returns on an "already exists"
// collision. No resource auto-adopts the existing record, and the reason is
// worth stating once.
//
// Streamkap enforces unique names per tenant (per tenant/service for pipelines
// and transforms), so the collision means one of two things:
//
//  1. A previous apply created the record but lost the response (network,
//     timeout). State believes the resource is absent; the backend has it.
//     Recovery is `terraform import`.
//
//  2. A `lifecycle { create_before_destroy = true }` replace is in flight:
//     Terraform deposed the old live instance (id=X) and asked us to create the
//     new one, which collides on name with the still-present backend record X.
//
// Adopting — looking the record up by name and returning it as the create
// result — is right for (1) and destructive in (2): the new live state entry
// inherits the deposed entry's backend id, so the next step of the apply,
// destroying the deposed entry, deletes the record the live state now points at.
// That is not hypothetical. A customer trace showed four deposed pipeline
// entries all pointing at a single backend pipeline after repeated adoption.
//
// The two cases are indistinguishable from inside the API client, which has no
// state visibility, and a content-comparison adopt collapses to the same data
// loss under taint + create_before_destroy. So we fail loudly and hand the user
// the recovery steps: loud failure beats silent data loss.
//
// adoptConflict describes the resource that collided, so the shared message can
// name it precisely.
type adoptConflict struct {
	Kind        string // noun used in the message: "source", "pipeline", …
	Name        string
	UniqueScope string // what the name must be unique within: "tenant", "tenant/service"
	ImportAddr  string // address + id shape for `terraform import`
	ImportNote  string // optional extra guidance appended to the import bullet
	ListPath    string // endpoint for looking the id up
}

func adoptRefusedError(c adoptConflict, err error) error {
	importNote := c.ImportNote
	if importNote != "" {
		importNote = " " + importNote
	}
	return fmt.Errorf(
		"streamkap %[1]s %[2]q already exists on the backend, and auto-adoption is unsafe (it would risk destroying the live %[1]s under create_before_destroy). Recovery options:\n"+
			"  • If the old %[1]s was deleted moments ago (a replace, or a destroy and then an apply), the backend keeps its name until the teardown it runs in the background finishes. Wait a minute and re-run apply.\n"+
			"  • If this is a `lifecycle { create_before_destroy = true }` replace: remove that directive — Streamkap enforces unique %[1]s names per %[3]s, so a new and an old %[1]s cannot coexist by name. Use the default destroy-then-create, or rename so the two can briefly coexist.\n"+
			"  • If you have deposed entries from earlier failed applies (shown in `terraform plan` as `<address> (destroy deposed <key>)`), back up state and compare their backend IDs before applying. If a deposed and current instance share an ID, resolve the state collision before Terraform destroys the live record. See docs/MIGRATION.md → \"Known limitations\".\n"+
			"  • If this is recovering from an apply that lost its response: run `terraform import %[4]s`.%[5]s Find the id in the Streamkap UI or via `GET %[6]s?partial_name=%[2]s`, then re-run apply.\n"+
			"Original backend error: %[7]w",
		c.Kind, c.Name, c.UniqueScope, c.ImportAddr, importNote, c.ListPath, err,
	)
}

// IsNotFound reports whether err says the addressed record does not exist.
// Delete paths treat it as success: the desired end state (absent) already
// holds, and failing instead forces the user into `terraform state rm` whenever
// a resource was removed out of band.
func IsNotFound(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.StatusCode == http.StatusNotFound {
		return true
	}
	// Only trust the wording on client errors. A 5xx mentioning "not found"
	// is a backend failure, not a statement about the record.
	if apiErr.StatusCode < 400 || apiErr.StatusCode >= 500 {
		return false
	}
	detail := strings.ToLower(apiErr.classifiedText())
	for _, phrase := range notFoundDetails {
		if strings.Contains(detail, phrase) {
			return true
		}
	}
	return false
}

type Config struct {
	BaseURL        string `mapstructure:"base_url"`
	AdminTenantID  string
	AdminServiceID string

	// Retry overrides the backoff applied to retryable failures. Nil means
	// DefaultRetryConfig(). Tests set it to keep a mocked 5xx from sleeping
	// through a real 10-60s backoff.
	Retry *RetryConfig
}

// tokenRenewSkew renews the access token this long before it actually expires,
// so a request issued just under the wire doesn't cross the boundary in flight.
const tokenRenewSkew = 60 * time.Second

// channelHeader tells the API a request came from Terraform, so the Activity
// log can attribute the change. It is attribution only, not a permission.
const (
	channelHeader = "X-Streamkap-Channel"
	channelValue  = "terraform"
)

type streamkapAPI struct {
	cfg    *Config
	client *http.Client

	// mu guards the token and the credentials used to renew it. The client is
	// shared by every resource and Terraform runs CRUD concurrently, so the
	// per-request read and the renewal write must be serialized.
	mu          sync.Mutex
	token       *Token
	tokenExpiry time.Time
	clientID    string
	secret      string

	// renewMu single-flights renewal: on a token expiry every in-flight
	// request 401s at once, and without this they would all hit the auth
	// endpoint simultaneously.
	renewMu sync.Mutex

	// settings caches ConnectorSettings answers for the life of the client: a
	// plan asks once per resource, and a service's settings do not change
	// while it runs.
	settingsMu sync.Mutex
	settings   map[string]map[string]ConnectorSetting

	// retryCfg is DefaultRetryConfig() in production. Tests shrink the delays so
	// they exercise the retry path without sleeping through a real backoff.
	retryCfg RetryConfig
}

func NewClient(cfg *Config) StreamkapAPI {
	retry := DefaultRetryConfig()
	if cfg != nil && cfg.Retry != nil {
		retry = *cfg.Retry
	}
	return &streamkapAPI{
		cfg:      cfg,
		client:   http.DefaultClient,
		retryCfg: retry,
	}
}

func (s *streamkapAPI) SetToken(token *Token) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.token = token
	s.tokenExpiry = time.Time{}
	// Frontegg reports the lifetime in seconds; `expires` is a formatted string
	// whose layout we don't pin. With no lifetime we simply never renew ahead of
	// time and fall back to renewing when a 401 arrives.
	if token != nil && token.ExpiresIn > 0 {
		s.tokenExpiry = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
	}
}

// bearer returns the access token currently on the client and whether it is
// close enough to expiry to renew before using it.
func (s *streamkapAPI) bearer() (token string, expiring bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.token == nil {
		return "", false
	}
	if !s.tokenExpiry.IsZero() && time.Now().After(s.tokenExpiry.Add(-tokenRenewSkew)) {
		return s.token.AccessToken, true
	}
	return s.token.AccessToken, false
}

// credentials returns the client credentials captured by GetAccessToken. They
// are empty when the caller only ever handed us a token via SetToken, in which
// case the client cannot renew and a 401 is returned to the caller as-is.
func (s *streamkapAPI) credentials() (clientID, secret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clientID, s.secret
}

func (s *streamkapAPI) canRenewToken() bool {
	clientID, secret := s.credentials()
	return clientID != "" && secret != ""
}

// renewToken exchanges the stored client credentials for a fresh access token.
// staleToken is the bearer whose request just failed: if another goroutine
// renewed past it while this one waited on renewMu, that renewal serves us too
// and we return without a second call to the auth endpoint.
func (s *streamkapAPI) renewToken(ctx context.Context, staleToken string) error {
	s.renewMu.Lock()
	defer s.renewMu.Unlock()

	if current, _ := s.bearer(); current != "" && current != staleToken {
		return nil
	}

	clientID, secret := s.credentials()
	if clientID == "" || secret == "" {
		return errors.New("renewToken: the API client holds no client credentials, cannot renew the access token")
	}

	token, err := s.authenticate(ctx, clientID, secret)
	if err != nil {
		return fmt.Errorf("renewToken: re-authentication failed: %w", err)
	}
	s.SetToken(token)
	tflog.Debug(ctx, "Renewed the Streamkap access token")
	return nil
}

func (s *streamkapAPI) doRequest(ctx context.Context, req *http.Request, result any) error {
	// A GET is idempotent, so a transient failure is safe to replay. Reads went
	// out with no retry at all, so a single 502 from the gateway during Read or
	// ImportState failed the whole apply:
	//
	//   Unable to read source: GET /sources/<id>?secret_returned=true:
	//   non-JSON response body: <html> … 502 Bad Gateway …
	//
	// Writes keep their explicit doRequestWithRetry call sites: replaying a POST
	// or PUT is a decision each one has to make for itself.
	if req.Method == http.MethodGet {
		return s.doRequestWithRetry(ctx, req, result)
	}
	return s.do(ctx, req, result, true)
}

// do sends req and decodes the response. When renewal is allowed (every call
// but the token exchange itself, which would recurse), a token that is about to
// expire is renewed up front, and a 401 triggers one renewal plus a replay of
// the original request: an apply lasting longer than the token TTL used to fail
// every remaining resource with an opaque 401.
func (s *streamkapAPI) do(ctx context.Context, req *http.Request, result any, allowRenew bool) error {
	bearer, expiring := s.bearer()
	if allowRenew && expiring && s.canRenewToken() {
		if err := s.renewToken(ctx, bearer); err != nil {
			// The current token may still be inside the skew window and work.
			// Don't fail a request we haven't even sent — if the token really is
			// dead the 401 path below renews again and surfaces the failure.
			tflog.Warn(ctx, fmt.Sprintf("Proactive token renewal failed, continuing with the current token: %s", err))
		} else {
			bearer, _ = s.bearer()
		}
	}

	err := s.send(ctx, req, result, bearer)
	if !allowRenew || !isUnauthorized(err) || !s.canRenewToken() {
		return err
	}

	if renewErr := s.renewToken(ctx, bearer); renewErr != nil {
		return fmt.Errorf("%w (renewing the access token after the 401 also failed: %v)", err, renewErr)
	}
	if rewindErr := rewindBody(req); rewindErr != nil {
		return fmt.Errorf("%w (could not replay the request after renewing the access token: %v)", err, rewindErr)
	}
	fresh, _ := s.bearer()
	return s.send(ctx, req, result, fresh)
}

func (s *streamkapAPI) send(ctx context.Context, req *http.Request, result any, bearer string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(channelHeader, channelValue)

	if bearer != "" {
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", bearer))
	}

	if s.cfg.AdminTenantID != "" {
		req.Header.Set("X-Admin-Tenant-Id", s.cfg.AdminTenantID)
	}
	if s.cfg.AdminServiceID != "" {
		req.Header.Set("X-Admin-Service-Id", s.cfg.AdminServiceID)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}

	defer resp.Body.Close()

	requestID := resp.Header.Get("X-Request-Id")
	if requestID != "" {
		tflog.Debug(ctx, fmt.Sprintf("%s %s → %d (request_id=%s)", req.Method, req.URL, resp.StatusCode, requestID))
	}

	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return fmt.Errorf("%s %s → %d: failed to read response body: %w", req.Method, req.URL, resp.StatusCode, readErr)
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		// The backend's normal error shape is `{"detail": "..."}`, but a non-2xx
		// can also come from an intermediate layer (nginx 502/504, load balancer,
		// auth redirect) and arrive as HTML. Returning only the bare JSON parse
		// error ("invalid character '<' looking for beginning of value") strips
		// every actionable hint, which has been a recurring debugging dead-end.
		var envelope struct {
			Fields []APIFieldError `json:"fields"`
		}
		_ = json.Unmarshal(body, &envelope) // a body without fields, or not JSON, leaves none
		sent, err := secretsOf(ctx, req)
		if err != nil {
			for i := range envelope.Fields {
				envelope.Fields[i].Message = "message withheld with the error detail"
			}
			return &APIError{
				StatusCode: resp.StatusCode,
				Detail:     fmt.Sprintf("%s %s: error detail withheld, because the request could not be re-read to mask the secrets it sent: %v", req.Method, req.URL, err),
				RequestID:  requestID,
				Fields:     envelope.Fields,
				raw:        string(body),
			}
		}
		named, _ := ctx.Value(sentSecretsKey{}).([]string)
		secrets := secretForms(append(slices.Clone(sent), named...))
		for i := range envelope.Fields {
			envelope.Fields[i].Message = maskSentSecrets(envelope.Fields[i].Message, secrets)
		}
		// Masking runs before snippet, which cuts and flattens the text and
		// would split a secret or change its newlines.
		if detail, structured, ok := parseAPIErrorDetail(body); ok {
			shown := maskSentSecrets(detail, secrets)
			if structured {
				shown = snippet([]byte(shown))
			}
			return &APIError{StatusCode: resp.StatusCode, Detail: shown, RequestID: requestID, Fields: envelope.Fields, raw: detail}
		}
		prefix := fmt.Sprintf("%s %s: non-JSON response body: ", req.Method, req.URL)
		raw := string(body)
		if json.Valid(body) {
			prefix = fmt.Sprintf("%s %s: JSON error response: ", req.Method, req.URL)
			raw = redactSensitiveErrorJSON(body)
		}
		shown := snippet([]byte(maskSentSecrets(raw, secrets)))
		if !json.Valid(body) {
			tflog.Debug(ctx, fmt.Sprintf("%s %s → %d: response body not JSON: %s", req.Method, req.URL, resp.StatusCode, shown))
		}
		return &APIError{StatusCode: resp.StatusCode, Detail: prefix + shown, RequestID: requestID, Fields: envelope.Fields, raw: prefix + raw}
	}

	// A 2xx with an empty body is a success with nothing to decode — the
	// kafka-user and client-credential deletes answer exactly that. Handing it
	// to the decoder reports io.EOF and turns a successful call into a failure.
	if len(bytes.TrimSpace(body)) == 0 {
		tflog.Debug(ctx, fmt.Sprintf("%s %s → %d with an empty body; nothing to decode", req.Method, req.URL, resp.StatusCode))
		return nil
	}

	if err := json.Unmarshal(body, result); err != nil {
		return fmt.Errorf("%s %s → %d: failed to decode response body: %w", req.Method, req.URL, resp.StatusCode, err)
	}
	return nil
}

type requestSecretsKey struct{}

// requestSecretsCache holds one request's secrets, read on its first failed
// attempt and reused by its retries. It belongs to req alone: a token renewal
// sends its own request on the same ctx.
type requestSecretsCache struct {
	req    *http.Request
	once   sync.Once
	values []string
	err    error
}

func secretsOf(ctx context.Context, req *http.Request) ([]string, error) {
	cache, ok := ctx.Value(requestSecretsKey{}).(*requestSecretsCache)
	if !ok || cache.req != req {
		return requestSecrets(req)
	}
	cache.once.Do(func() { cache.values, cache.err = requestSecrets(req) })
	return cache.values, cache.err
}

// requestSecrets reads the secret values req sent, to mask them in its error.
// A request without a body sent none.
func requestSecrets(req *http.Request) ([]string, error) {
	if req.GetBody == nil {
		return nil, nil
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	defer body.Close()
	sent, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	return sentSecrets(sent), nil
}

// parseAPIErrorDetail returns the body's `detail` unmasked and uncut. A
// structured detail is re-encoded with its secret-named keys redacted, and the
// caller shortens it.
func parseAPIErrorDetail(body []byte) (detail string, structured bool, ok bool) {
	var envelope struct {
		Detail json.RawMessage `json:"detail"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || len(envelope.Detail) == 0 {
		return "", false, false
	}
	if err := json.Unmarshal(envelope.Detail, &detail); err == nil {
		return detail, false, strings.TrimSpace(detail) != ""
	}
	return redactSensitiveErrorJSON(envelope.Detail), true, true
}

func isUnauthorized(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized
}

// rewindBody restores req.Body so the request can be sent again (retry, or
// replay after a token renewal). http.NewRequest* populates GetBody for the
// in-memory body types this client uses, so the payload is always reproducible;
// a request built any other way fails loudly here rather than silently
// replaying an empty body.
func rewindBody(req *http.Request) error {
	if req.Body == nil || req.Body == http.NoBody {
		return nil
	}
	if req.GetBody == nil {
		return fmt.Errorf("rewindBody: %s %s carries a body that cannot be replayed", req.Method, req.URL)
	}
	body, err := req.GetBody()
	if err != nil {
		return fmt.Errorf("rewindBody: failed to rewind the body of %s %s: %w", req.Method, req.URL, err)
	}
	req.Body = body
	return nil
}

// snippet trims a response body to a single-line preview suitable for error
// messages. Used for surfacing HTML/non-JSON error bodies that would
// otherwise be lost behind a bare json-decoder error.
func snippet(b []byte) string {
	const maxLen = 200
	s := strings.TrimSpace(string(b))
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	if len(s) > maxLen {
		s = s[:maxLen] + "...[truncated]"
	}
	if s == "" {
		s = "(empty body)"
	}
	return s
}

// doRequestWithRetry replays req on a transient failure. Writes call it
// explicitly; GETs reach it through doRequest, which is why the inner call goes
// straight to do() — routing it back through doRequest would recurse.
func (s *streamkapAPI) doRequestWithRetry(ctx context.Context, req *http.Request, result any) error {
	cfg := s.retryCfg
	ctx = context.WithValue(ctx, requestSecretsKey{}, &requestSecretsCache{req: req})

	return RetryWithBackoff(ctx, cfg, func() error {
		if err := rewindBody(req); err != nil {
			return err
		}
		return s.do(ctx, req, result, true)
	})
}

// deleteResource issues a DELETE and treats "the record is already gone" as
// success. Terraform's desired end state after a destroy is absence; failing
// because someone deleted the resource in the UI first only forces the user to
// run `terraform state rm`. opName names the calling API method so the debug
// log and any error identify it.
func (s *streamkapAPI) deleteResource(ctx context.Context, opName, reqURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, reqURL, http.NoBody)
	if err != nil {
		return fmt.Errorf("%s: failed to build the delete request: %w", opName, err)
	}
	tflog.Debug(ctx, fmt.Sprintf(
		"%s request details:\n"+
			"\tMethod: %s\n"+
			"\tURL: %s\n",
		opName,
		req.Method,
		req.URL.String(),
	))

	var resp json.RawMessage
	if err := s.doRequestWithRetry(ctx, req, &resp); err != nil {
		if IsNotFound(err) {
			tflog.Info(ctx, fmt.Sprintf("%s: the backend reports the record does not exist; treating the delete as done", opName))
			return nil
		}
		return err
	}
	return nil
}
