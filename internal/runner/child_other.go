//go:build !windows

package runner

import "os/exec"

// sysChild holds nothing outside Windows: a kill reaches the child alone, as
// the terminal reaches its process group.
type sysChild struct{}

func prepare(*exec.Cmd) {}

func (*sysChild) attach(*exec.Cmd) error { return nil }

func (*sysChild) kill() bool { return false }

func (*sysChild) close() {}
