package main

import "github.com/jimbeveridge/loghorn/internal/collect"

// cmdCollect runs a command and saves its telemetry to files. It reads no
// config, data folder or socket, so it never touches serve.
func cmdCollect(args []string, env cliEnv) int {
	fs := newFlagSet("collect", collect.Usage("loghorn"), env)
	o := collect.Options{Prog: "loghorn", Stderr: env.stderr}
	collect.Flags(fs, &o)
	pos, code, ok := parseCmd(fs, args, false)
	if !ok {
		return code
	}
	o.Args = pos
	if err := o.Check(); err != nil {
		return usageError(env, "%v", err)
	}
	return collect.Run(o)
}
