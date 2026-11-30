// Package e2e holds regreen's end-to-end tests and nothing else. They drive
// the four MCP tools the way a coding agent does, through a real MCP client
// and server joined in memory, against a real fix.Service, temporary git
// repositories with a local bare remote, and a faked CI provider. They assert
// only on what an outside observer sees: tool results, the remote's refs and
// commit trailers, and the developer's working tree.
package e2e
