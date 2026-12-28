//go:build !linux

package main

import "context"

func probePing(context.Context, string) Result {
	return Result{Msg: say("Le ping n'est disponible que sous Linux")}
}

func diskUsage(string) (used, total uint64) { return 0, 0 }

func disableEcho() (restore func(), ok bool) { return func() {}, false }
