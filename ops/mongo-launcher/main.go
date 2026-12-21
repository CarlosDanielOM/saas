// dima-launcher: temporary Compose entrypoint that holds an unchanged app image closed during the MongoDB
// maintenance window and execs the image's own command once the writer pause opens for the right database.
//
//	launcher -- CMD [ARGS...]           hold closed, then syscall.Exec(CMD) (container entrypoint)
//	launcher status [--expect closed|paused|match|start]   read-only probe inside a container
//	launcher authority write --file F --authority local|remote --target SPEC --reason TEXT
//	launcher authority show --file F
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

func usage() int {
	fmt.Fprintln(os.Stderr, "usage: launcher -- CMD [ARGS...] | status [--expect closed|paused|match|start] | authority write|show ...")
	return 2
}

func authorityCmd(args []string) int {
	if len(args) == 0 {
		return usage()
	}
	sub, file, authority, reason := args[0], "", "", ""
	var targets []Endpoint
	for i := 1; i < len(args); i += 2 {
		if i+1 >= len(args) {
			return usage()
		}
		v := args[i+1]
		switch args[i] {
		case "--file":
			file = v
		case "--authority":
			authority = v
		case "--reason":
			reason = v
		case "--target":
			t, err := ParseTarget(v)
			if err != nil {
				fmt.Fprintln(os.Stderr, "--target:", err)
				return 2
			}
			targets = append(targets, t)
		default:
			return usage()
		}
	}
	var a Authority
	var err error
	switch sub {
	case "write":
		a, err = writeAuthority(file, authority, reason, targets, time.Now())
	case "show":
		var data []byte
		if data, err = os.ReadFile(file); err == nil {
			a, err = decodeAuthority(data)
		}
	default:
		return usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "authority:", err)
		return 3
	}
	out, _ := json.MarshalIndent(a, "", "  ")
	fmt.Println(string(out))
	return 0
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		os.Exit(usage())
	}
	switch args[0] {
	case "--":
		os.Exit(run(args[1:], time.Second, syscallExec))
	case "status":
		os.Exit(status(args[1:]))
	case "authority":
		os.Exit(authorityCmd(args[1:]))
	}
	os.Exit(usage())
}
