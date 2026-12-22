// Command dashboard-dev serves the dashboard's data, /dashboard/api, with
// mock usage, for working on the web app in web/src/. Every request is signed in
// as "leo"; there is no real sign-in and no provider access. It also serves
// the last web build at /dashboard; web/dev.sh runs it with
// Vite for live reload.
//
//	go run ./cmd/dashboard-dev [-listen 127.0.0.1:7700] [-picture URL]
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/cheetahbyte/soma/pkg/server"
	"github.com/cheetahbyte/soma/pkg/soma"
	"github.com/cheetahbyte/soma/pkg/wire"
)

const viewer = "leo"

type model struct {
	upstream, name string
	price          float64 // dollars per million input tokens, roughly
}

var models = []model{
	{"anthropic", "claude-opus-5-5", 25},
	{"chatgpt", "gpt-6.2-astra", 12},
	{"anthropic", "claude-fable-5-2", 4},
	{"openrouter", "kimi-k3", 1},
}

// How busy each person is, from 0 to 1. "idle" has an account but no usage.
var people = []struct {
	name  string
	level float64
}{{"leo", 1}, {"noah", 0.6}, {"jace", 0.35}, {"mira-k", 0.15}, {"idle", 0}}

func main() {
	listen := flag.String("listen", "127.0.0.1:7700", "address to serve on")
	picture := flag.String("picture", "", "HTTPS avatar URL for "+viewer+"; initials without one")
	flag.Parse()

	root, err := os.MkdirTemp("", "soma-dashboard-dev-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(root)
	if err := seed(root, time.Now()); err != nil {
		log.Fatal(err)
	}
	if err := server.SetPicture(root, viewer, *picture); err != nil {
		log.Fatal(err)
	}
	m, err := server.NewMulti(server.MultiOptions{
		Root:        root,
		BrowserUser: func(*http.Request) (string, error) { return viewer, nil },
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(os.Stderr, "dashboard-dev: http://%s%s\n", *listen, server.DashboardPath)
	log.Fatal(http.ListenAndServe(*listen, m.Handler()))
}

// seed creates the accounts and 180 days of usage, the same every run.
func seed(root string, now time.Time) error {
	r := rand.New(rand.NewPCG(1, 2))
	const upstreams = `{"providers": {
		"anthropic": {"api": "openai-chat", "baseUrl": "http://127.0.0.1:1", "apiKey": "mock", "models": [{"id": "claude-opus-5-5"}, {"id": "claude-fable-5-2", "thinking": ["low", "high"]}]},
		"openrouter": {"api": "openai-chat", "baseUrl": "http://127.0.0.1:1", "apiKey": "mock", "models": [{"id": "kimi-k3"}]}
	}}`
	if err := os.WriteFile(filepath.Join(root, "models.json"), []byte(upstreams), 0o600); err != nil {
		return err
	}
	for i, p := range people {
		name, err := server.OIDCUser(root, "https://identity.example", fmt.Sprint("subject-", i), p.name)
		if err != nil {
			return err
		}
		if name == viewer {
			for _, app := range [][2]string{{"callosum", "MacBook Pro"}, {"callosum", "home-server"}, {"axon", ""}} {
				if _, _, err := server.MintToken(server.UserDir(root, name), app[0], app[1], 0); err != nil {
					return err
				}
			}
		}
		f, err := os.Create(filepath.Join(server.UserDir(root, name), "usage.jsonl"))
		if err != nil {
			return err
		}
		w := bufio.NewWriter(f)
		seq := int64(1)
		for day := 180; day >= 0; day-- {
			n := int(p.level * float64(r.IntN(40)))
			if wd := now.AddDate(0, 0, -day).Weekday(); wd == time.Saturday || wd == time.Sunday {
				n /= 4
			}
			for range n {
				m := models[r.IntN(len(models))]
				in, cached, out := 2000+r.IntN(20000), r.IntN(60000), 500+r.IntN(4000)
				stop := soma.StopEnd
				if r.IntN(60) == 0 {
					stop = soma.StopError
				}
				line, err := json.Marshal(wire.UsageEntry{
					Seq:      seq,
					Time:     now.AddDate(0, 0, -day).Add(-time.Duration(r.IntN(10)) * time.Hour),
					Upstream: m.upstream, Model: m.name, StopReason: stop,
					TTFTMS: int64(300 + r.IntN(1500)),
					Usage: soma.Usage{Input: in, Output: out, CacheRead: cached,
						Cost: float64(in+out*5+cached/10) / 1e6 * m.price},
				})
				if err != nil {
					return err
				}
				w.Write(append(line, '\n'))
				seq++
			}
		}
		if err := w.Flush(); err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}
