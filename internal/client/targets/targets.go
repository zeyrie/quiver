// Package targets is the registry of target adapters the CLI knows (docs/06-agent-targets.md). Each adapter
// lives in its own subpackage and implements apply.Target. The built-in skill store is always on; the agent
// tool adapters are opencode, claude-code, codex and agents. Which of them run on a machine is decided by
// Resolve (resolve.go): a target runs when the profile lists it and the tool is installed here, with the
// [targets] override in config.toml on top.
package targets
