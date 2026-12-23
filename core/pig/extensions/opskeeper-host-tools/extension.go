// Package opskeeperhosttools is the agent-side half of the first-slice
// host toolset: one read-only tool definition — pig.host.status — whose
// implementation lives in the Manager process.
//
// The split is the same one opskeeper-sre-readonly makes on a node: this
// package declares a name, a description and a schema, and when the model
// calls the tool, its Execute carries the call to the host over a unix
// socket and returns what the host said. The implementation — reading the
// Manager's runtime registry row — is not here. It is in the Manager:
// core/manager/biz/pigruntime.HostStatusDispatcher.
//
// It deliberately does NOT adjudicate. The gate courier (opskeeper-gate)
// answers "may this run?" on the tool_call event before Execute is reached;
// this extension only runs the call, and the Manager's broker re-checks the
// same gateway before it dispatches. Two checks, two channels, the same
// shape the node plane uses.
//
// What the package contributes is declarative: a name the model can call, a
// schema that tells it how, and a description that tells it when.
package opskeeperhosttools

import (
	"encoding/json"
	"fmt"
	"os"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"

	"github.com/vincent-wuhan/opskeeper/core/wire"
)

// extensionName is how the agent names this extension in diagnostics.
const extensionName = "opskeeper-host-tools"

// HostStatusToolName is the runtime tool id the Manager's first-slice
// manifest declares for the host status tool (pigFirstSliceManifest in
// cmd/opskeeper/pigruntime_wiring.go).
const HostStatusToolName = "pig.host.status"

// Extension builds the host toolset.
//
// It reads only the broker socket path, at load, the same way the
// read-only SRE toolset does: a tool definition has to exist before the
// model can call it. A process started without the env var is an agent
// that holds a conversation and cannot query the host — and every call
// says which variable is unset rather than failing obscurely.
func Extension() *sdk.Extension {
	ext := sdk.New(extensionName)

	r := &router{
		socketPath: os.Getenv(wire.ToolSocketEnv),
		session:    sessionOf,
	}
	ext.RegisterTool(sdk.ToolDefinition{
		Name:        HostStatusToolName,
		Label:       HostStatusToolName,
		Description: hostStatusDescription,
		Parameters:  sdk.Schema{},
		Execute:     r.tool(HostStatusToolName),
	})
	return ext
}

// hostStatusDescription tells the model what this tool is and that it is
// read-only. It is the only thing the model has to decide whether to call it.
const hostStatusDescription = "Report the Manager's current view of this PiG runtime: its kind, profile, version, health, " +
	"and concurrency slots. Read-only: it changes nothing and takes no arguments. " +
	"Use it to check whether the runtime is healthy before concluding; do not retry it in a loop."

// router holds the connection to the host and speaks the broker protocol.
type router struct {
	// socketPath is the host's broker socket (wire.ToolSocketEnv). Empty
	// means no host, which every call reports rather than silently
	// succeeding.
	socketPath string
	// client is opened lazily and reopened on the first failure after a
	// break, so a dead host does not permanently deafen the agent and a
	// live one is not reconnected per call.
	client *client
	// session names the conversation for the host to look up. It is a
	// field so the lookup can be exercised without an agent runtime.
	session func(sdk.Context) string
}

// tool returns the Execute for the named tool.
//
// The name is bound here rather than read from the call so a tool cannot
// be talked into running a different one: the host looks up the name this
// package registered.
func (r *router) tool(name string) sdk.ToolFunc {
	return func(ctx sdk.Context, params map[string]any) (any, error) {
		session := ""
		if r.session != nil {
			session = r.session(ctx)
		}
		return r.run(session, name, params)
	}
}

// run carries one call to the host and shapes what comes back.
func (r *router) run(session, name string, params map[string]any) (any, error) {
	if r.client == nil {
		r.client = &client{path: r.socketPath}
	}
	reply, err := r.client.run(wire.ToolRequest{
		SessionID: session,
		ToolName:  name,
		Arguments: params,
	})
	if err != nil {
		// The message is written for the model. "connection refused" is not
		// something it can act on.
		return nil, fmt.Errorf(
			"%s was not run: the OpsKeeper host could not be reached (%v). "+
				"Do not retry the same call — report it so an operator can check the host.",
			name, err)
	}
	if !reply.OK() {
		// A refusal or a failure from the host is returned in the host's own
		// words so the model can read it and change course.
		return nil, fmt.Errorf("%s was not run: %s", name, reply.Error)
	}
	if len(reply.Result) == 0 {
		// An empty payload is still an answer; hand back an empty object in
		// the shape the agent runtime reads a tool result in.
		return sdk.ToolResult{Content: "{}"}, nil
	}
	// The result is decoded and handed back in the shape the agent runtime
	// reads a tool result in: content is text, details is the structure.
	var out any
	if err := json.Unmarshal(reply.Result, &out); err != nil {
		return nil, fmt.Errorf(
			"%s ran, but its result was not JSON this agent could read: %w", name, err)
	}
	return sdk.ToolResult{
		Content: string(reply.Result),
		Details: out,
	}, nil
}

// sessionOf reports the session the agent is serving.
//
// The host does not trust this — it resolves the caller from its own record
// — but sending it costs nothing and makes the exact lookup succeed whenever
// the identifiers happen to line up.
func sessionOf(ctx sdk.Context) string {
	id, err := ctx.GetSessionID()
	if err != nil {
		return ""
	}
	return id
}
