package broker

import (
	"encoding/json"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// Each token does all with its own platforms and nothing with each other one.
func TestEachPairOfPlatforms(t *testing.T) {
	f := newGate(t)
	platforms := []struct {
		name, token string
		k           key.Key
		cwd         string
	}{
		{"acme", acmeToken, acmeBot, "/work/ws/p-acme/" + acmeBot.ID() + "/repo"},
		{"other", otherToken, otherBot, "/work/ws/p-other/" + otherBot.ID() + "/repo"},
		{"multica", masterToken, multicaBot, "/work/ws/a/b/workdir"},
		{"local", masterToken, key.Local("bot", "1"), "/work/ws/local/1"},
	}
	start := func(token string, k key.Key, cwd string) (code int, id string) {
		b, _ := json.Marshal(wire.RunRequest{Key: k, Program: "claude", Argv: []string{"-p", "x"}, Cwd: cwd, Paths: []string{cwd}})
		code, answer := f.do("POST", "/v1/runs", token, string(b))
		var res struct {
			ID string `json:"run_id"`
		}
		_ = json.Unmarshal([]byte(answer), &res) // a refusal is a text
		return code, res.ID
	}
	check := func(what string, code, want int) {
		t.Helper()
		if code != want {
			t.Errorf("%s: HTTP %d, want %d", what, code, want)
		}
	}
	for _, to := range platforms {
		code, id := start(to.token, to.k, to.cwd)
		check(to.name+" starts its run", code, 201)
		for _, from := range platforms {
			pair := from.name + " to " + to.name + ": "
			if from.name != to.name {
				code, _ := start(from.token, from.k, to.cwd)
				check(pair+"a run in its folder", code, 400)
			}
			if from.token == to.token {
				continue
			}
			code, _ := start(from.token, to.k, to.cwd)
			check(pair+"a run with its key", code, 403)
			for method, path := range map[string]string{"GET": "/stream", "DELETE": ""} {
				code, _ := f.do(method, "/v1/runs/"+id+path, from.token, "")
				check(pair+method+" of its run", code, 404)
			}
		}
		for _, from := range platforms {
			if from.token == to.token {
				continue
			}
			for _, rt := range [][2]string{{"GET", "stream"}, {"POST", "ack"}, {"POST", "calls/x"}, {"PUT", "off"}} {
				code, _ := f.do(rt[0], "/v1/adapters/"+to.name+"/"+rt[1], from.token, "{}")
				check(from.name+" to "+to.name+": "+rt[1], code, 401)
			}
		}
		code, _ = f.do("DELETE", "/v1/runs/"+id, to.token, "")
		check(to.name+" ends its run", code, 204)
	}
}
