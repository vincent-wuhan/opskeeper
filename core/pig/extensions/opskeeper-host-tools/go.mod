// Module opskeeper-host-tools is the agent-side half of the first-slice
// toolset the Manager hosts: one read-only tool definition whose
// implementation lives in the Manager process, reached over the broker
// socket (wire.ToolSocketEnv).
//
// It is its own module for the same reason the gate courier and the
// sre-readonly toolset are: PiG's extension host builds and runs it as a
// child process beside the agent, the Manager links none of it, and the two
// meet at a unix socket and the wire vocabulary in core.
//
// The dependency on core is deliberately narrow — only the broker protocol
// types. An extension that could reach the Manager's gateway would be able
// to answer its own adjudication question; it asks the host to run the
// tool, and the host decides.
module github.com/vincent-wuhan/opskeeper/core/pig/extensions/opskeeper-host-tools

go 1.26.0

require (
	github.com/MichaelKinsy/PiG/extensions/sdk v0.4.0
	github.com/vincent-wuhan/opskeeper/core v0.0.0
)

replace github.com/vincent-wuhan/opskeeper/core => ../../../
