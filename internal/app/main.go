package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Thanhbinh1905/greenhouse/internal/engine"
	"github.com/Thanhbinh1905/greenhouse/internal/terminal"
)

func Main() {
	for _, arg := range os.Args[1:] {
		if arg == "-h" || arg == "--help" {
			fmt.Print(`Usage:
  greenhouse              Open the interactive terminal screen.
                          Use the line client when stdin or stdout is not a
                          terminal, or TERM is unset or dumb.
  greenhouse axi          Read one JSON request from stdin; write one JSON
                          response to stdout. Invoke once per request.
  greenhouse axi inspect|watch|pipeline|decide|cancel|new|rerun|
                 rerun-from-start|resume|handback|recover|repair|
                 resolve-conflict|resolve-rules|review|migrate|
                 transcript|logs [flags]
                          Non-interactive protocol commands. Output is compact JSON.
                          inspect names the command that continues in "next"
                          pipeline --intent <text> --wait 8m
                          new starts a fresh standalone input after a stopped run
                          logs --step <stage> [--full|--offset N --follow --wait 1m]
                          watch --stream <id> --after N --wait 1m [--all]
  greenhouse daemon       Run the local state daemon.
  greenhouse stop         Stop the daemon; refuse while work is running.
  greenhouse [-h|--help]   Show this help (also: greenhouse axi --help).

Apply settings to the current run (JSON on stdin only):
  echo '{"version":2,"op":"attach"}' | greenhouse axi
  Copy run_id, input_id, gate_id and token (sent as expected) from the answer;
  run.configs[-1].settings holds the current settings. Send all of them back
  with your changes, a reason and an action_id no other run has used:
  {"version":2,"op":"apply","run_id":"<run_id>","input_id":"<input_id>",
   "gate_id":"<gate_id>","expected":"<token>","action_id":"apply-<token>",
   "reason":"select the review model",
   "settings":{"mode":"auto","preset":"one-pass","limit":4,
    "rules":["unslop","no-comments"],
    "reviewer_backend":"claude","reviewer_model":"claude-sonnet-5-6",
    "reviewer_effort":"","fixer_backend":"claude",
    "fixer_model":"claude-sonnet-5-6","fixer_effort":"",
    "executor_timeout":"45m","auto_resume":""}}
  mode: auto|ask|yolo   preset: one-pass|full   limit: 1-1000
  backend: pi|claude|codex (pi models are provider/model)
  An empty model or effort selects the native default.

Host review (protocol version 2):
  attach (or new) with host identity, apply settings, resolve-rules,
  prepare with intent (what the change should do) and target (an exact commit).
  Review uses the merge-base of target and the candidate as the diff base.
  review requires a host grant for each review round; watch follows progress.
  Read host_result for the verdict and check current before accepting it.

Complete host requests and response fields: docs/embedding.md
`)
			return
		}
	}
	h, e := engine.Home()
	if e == nil {
		path, _ := os.Getwd()
		switch {
		case len(os.Args) == 1:
			e = terminal.Run(h, path)
		case len(os.Args) == 2 && os.Args[1] == "daemon":
			e = engine.Daemon(h)
		case len(os.Args) == 2 && os.Args[1] == "stop":
			var v engine.Response
			v, e = engine.Send(h, engine.Request{Version: engine.MaxVersion, Op: "stop"}, false)
			if e == nil {
				if v.Outcome != "ok" {
					e = errors.New(v.Error)
				} else {
					_, e = fmt.Fprintln(os.Stdout, v.Explanation)
				}
			}
		case len(os.Args) > 2 && os.Args[1] == "axi":
			var v engine.Response
			v, e = axiCommand(h, path, os.Args[2:])
			if e == nil {
				e = json.NewEncoder(os.Stdout).Encode(compactResponse(nameNext(v)))
			}
		case len(os.Args) == 2 && os.Args[1] == "axi":
			var q engine.Request
			d := json.NewDecoder(io.LimitReader(os.Stdin, 65536))
			d.DisallowUnknownFields()
			e = d.Decode(&q)
			if e == nil {
				q.Path = path
				q.Client = "axi"
				var v engine.Response
				v, e = engine.Send(h, q, true)
				if e == nil {
					e = json.NewEncoder(os.Stdout).Encode(v)
				}
			}
		default:
			e = errors.New("usage: greenhouse [axi|daemon|stop]")
		}
	}
	if e != nil {
		if len(os.Args) > 1 && os.Args[1] == "axi" {
			if encodeErr := json.NewEncoder(os.Stdout).Encode(engine.Response{Version: 1, Outcome: "error", Error: e.Error()}); encodeErr != nil {
				if _, writeErr := fmt.Fprintln(os.Stderr, errors.Join(e, encodeErr)); writeErr != nil {
					os.Exit(1)
				}
			}
		} else {
			fmt.Fprintln(os.Stderr, e)
		}
		os.Exit(1)
	}
}
