//go:build !windows

package build

import "github.com/moby/buildkit/client"

func dialOpts(string) []client.ClientOpt { return nil }
