package generated

import (
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
)

// APISource is what tfgen generates for one API source: its schema, model
// and the form rules the provider checks at plan time.
type APISource struct {
	Code          string
	DisplayName   string
	Schema        func() schema.Schema
	FieldMappings map[string]string
	NewModel      func() any
	// AuthModeField selects how the source signs in; empty when it has one way.
	AuthModeField string
	Conditions    []APICondition
	Dependencies  []APIDependency
	Requirements  []APIRequirement
	OAuth         APIOAuth
}

// APICondition is an API-source field the form shows only while
// ConditionField holds one of ConditionValues; ConditionDefault applies when
// it is unset. A Required field must be set whenever it is shown.
type APICondition struct {
	Field            string
	ConditionField   string
	ConditionValues  []string
	ConditionDefault string
	Required         bool
}

// APIDependency is a field that, when set, needs every field in Requires set
// too.
type APIDependency struct {
	Field    string
	Requires []string
}

// APIRequirement is a field the form requires by a JSON-schema if/then/else
// rule on ConditionField: while the condition holds (ConditionField equals
// one of ConditionValues, or a list ConditionField contains one), or, with
// Otherwise, while it does not. UnsetHolds is whether the condition holds
// while ConditionField is unset: by the form's default when it has one.
type APIRequirement struct {
	Field           string
	ConditionField  string
	ConditionValues []string
	UnsetHolds      bool
	Otherwise       bool
	// Minimum and Maximum bound a numeric Field while the rule applies.
	HasMinimum bool
	Minimum    float64
	HasMaximum bool
	Maximum    float64
}

// APIOAuth describes an API source's Connect (OAuth) flows. Flows with an
// empty AuthModeField means Connect is the vendor's only way to sign in.
type APIOAuth struct {
	AuthModeField   string
	AuthModeDefault string
	// HostField names the config field the grant is authorized for (the
	// Zendesk subdomain), HostScopeField the field that qualifies it (the
	// SharePoint cloud): changing either needs a new grant.
	HostField      string
	HostScopeField string
	// Flows has one entry per auth mode that signs in through Connect; a
	// vendor without AuthModeField has one, with an empty AuthModeValue.
	Flows []APIOAuthFlow
}

// APIOAuthFlow is one Connect flow: the auth mode it signs in and the CLI
// command that starts it, with the options it needs. A BrowserPicker flow
// has no command: after consent the user picks files in a browser picker
// (Google Sheets), which only the Streamkap UI runs.
type APIOAuthFlow struct {
	AuthModeValue  string
	ConnectCommand string
	BrowserPicker  bool
}

// Enabled reports whether the vendor signs in through Connect in any mode.
func (o APIOAuth) Enabled() bool { return len(o.Flows) > 0 }

// Flow is the Connect flow that mode signs in through; ok is false for a
// mode that signs in with pasted credentials.
func (o APIOAuth) Flow(mode string) (flow APIOAuthFlow, ok bool) {
	i := slices.IndexFunc(o.Flows, func(flow APIOAuthFlow) bool { return flow.AuthModeValue == mode })
	if i < 0 {
		return APIOAuthFlow{}, false
	}
	return o.Flows[i], true
}
