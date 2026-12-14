//go:build linux

// Command saxvm-agent is PID 1 inside a saxvm VM (see package agent).
package main

import "github.com/asc/sax/engine/saxvm/agent"

func main() { agent.Main() }
