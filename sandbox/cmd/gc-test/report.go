package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// maxEmbed is the limit of the pictures in report.html. The page is one file
// of 8 MB at most, because Multica shows a page only in that form.
const maxEmbed = 5 << 20

type reportItem struct {
	*testplan.ItemResult
	State string
	Shots []template.URL
	Pic   template.URL
	Names []string // of all the pictures
}

type reportScenario struct {
	Name, State string
	Items       []reportItem
}

// report makes report.html: failures first, then the scenarios.
func (r *runner) report() []byte {
	left := maxEmbed
	small := func(name string, width int) template.URL {
		if name == "" || left <= 0 {
			return ""
		}
		to := r.path(gcDir, "results", "small.jpg")
		_ = os.MkdirAll(filepath.Dir(to), 0o755)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, code, err := r.do(ctx, command{name: "sips", args: []string{"-s", "format", "jpeg", "-s", "formatOptions", "70", "-Z", fmt.Sprint(width), filepath.Join(r.dir, name), "--out", to}})
		if err != nil || code != 0 {
			return ""
		}
		b, err := os.ReadFile(to)
		if err != nil || len(b)*4/3 > left {
			return ""
		}
		left -= len(b) * 4 / 3
		return template.URL("data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(b))
	}
	var list []reportScenario
	// An item can be in two scenarios: its pictures go in once.
	shown := map[*testplan.ItemResult]bool{}
	scs := r.res.Scenarios()
	rank := map[string]int{testplan.Failed: 0, testplan.NotRun: 1, testplan.Passed: 2}
	slices.SortStableFunc(scs, func(a, b testplan.Scenario) int { return rank[a.State] - rank[b.State] })
	for _, s := range scs {
		x := reportScenario{Name: s.Name, State: s.State}
		for _, it := range s.Items {
			ri := reportItem{ItemResult: it, State: it.State, Names: it.Shots}
			if !shown[it] {
				shown[it] = true
				ri.Pic = small(it.Picture, 900)
				for i, p := range it.Shots {
					if i == 8 {
						break
					}
					if u := small(p, 420); u != "" {
						ri.Shots = append(ri.Shots, u)
					}
				}
			}
			x.Items = append(x.Items, ri)
		}
		list = append(list, x)
	}
	p, f, n := r.res.Count()
	var b bytes.Buffer
	err := reportPage.Execute(&b, map[string]any{"R": &r.res, "S": list, "P": p, "F": f, "N": n, "Total": p + f + n,
		"Time": r.res.Ended.Sub(r.res.Started).Round(time.Second), "Not": r.res.NotEvidence()})
	if err != nil {
		return []byte("report: " + err.Error())
	}
	return b.Bytes()
}

var reportPage = template.Must(template.New("r").Funcs(template.FuncMap{
	"word": func(s string) string {
		return map[string]string{"passed": "Passed", "failed": "Failed", "not_run": "Not run", "skipped": "Skipped"}[s]
	},
	"mark": func(s string) string {
		return map[string]string{"passed": "✓", "failed": "✕", "not_run": "–", "skipped": "–"}[s]
	},
	"short": func(s string) string { return s[:min(len(s), 8)] },
	"line":  func(s string) string { return oneLine(s, 500) },
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Test report: {{.R.Plan}}</title>
<style>
:root{--bg:#f6f6f3;--card:#fff;--ink:#1c1c1a;--soft:#5f5f5a;--line:#dcdcd5;--good:#1d7a46;--bad:#b3261e;--none:#8a5a00}
@media (prefers-color-scheme:dark){:root{--bg:#161614;--card:#20201d;--ink:#eeeee9;--soft:#a9a9a1;--line:#3a3a35;--good:#5fc48a;--bad:#ff8a80;--none:#e0b25a}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--ink);font:16px/1.5 -apple-system,system-ui,sans-serif}
main{max-width:960px;margin:0 auto;padding:32px 20px 64px}h1{font-size:28px;line-height:1.2;margin:0 0 8px}h2{font-size:19px;margin:0}
.meta,.soft{color:var(--soft)}.warn{border:1px solid var(--none);color:var(--none);border-radius:8px;padding:10px 14px;margin:16px 0}
section{background:var(--card);border:1px solid var(--line);border-radius:10px;padding:16px 18px;margin:14px 0}
.passed{color:var(--good)}.failed{color:var(--bad)}.not_run,.skipped{color:var(--none)}
.head{display:flex;justify-content:space-between;gap:12px;align-items:baseline}.head b{white-space:nowrap}
.item{border-top:1px solid var(--line);margin-top:12px;padding-top:10px}.item p{margin:4px 0;overflow-wrap:anywhere}
.shots{display:flex;flex-wrap:wrap;gap:8px;margin-top:8px}.shots img{height:170px;border-radius:6px;border:1px solid var(--line)}
.pic{max-width:100%;max-height:560px;border-radius:8px;border:1px solid var(--line);margin-top:8px}
code{font:13px ui-monospace,Menlo,monospace;overflow-wrap:anywhere}ul{margin:4px 0;padding-left:20px}
</style></head><body><main>
<h1>{{if .R.BuildOnly}}The build {{.R.BuildWord}}, no test ran{{else if .F}}{{.F}} of {{.Total}} failed{{else if .N}}{{.N}} of {{.Total}} did not run{{else if .Total}}All {{.Total}} passed{{else}}No test ran{{end}}</h1>
<p class="meta">{{if .R.BuildOnly}}Build only{{else if .R.Partial}}Partial run{{else}}Full plan{{end}} · {{.R.Plan}}{{with .R.Commit}} · commit {{short .}}{{end}}{{with .R.Host}} · {{.}}{{end}}{{range .R.Devices}} · {{.Model}}, iOS {{.IOS}}{{with .ServicesOff}} ({{.}} background services off){{end}}{{end}} · {{.Time}}</p>
{{with .Not}}<p class="warn">Not evidence: {{.}}</p>{{end}}
{{with .R.Error}}<p class="warn">The run stopped: {{line .}}</p>{{end}}
{{range .R.Steps}}{{if ne .State "passed"}}<section><div class="head"><h2>{{.Kind}} {{.Name}}</h2><b class="{{.State}}">{{mark .State}} {{word .State}}</b></div><p><code>{{line .Reason}}</code></p></section>{{end}}{{end}}
{{range .S}}<section><div class="head"><h2>{{.Name}}</h2><b class="{{.State}}">{{mark .State}} {{word .State}}</b></div>
{{range .Items}}<div class="item"><p><b class="{{.State}}">{{mark .State}} {{.Device}}</b> · <code>{{.Entry}}</code> <span class="soft">{{printf "%.0f" .Seconds}} s{{if .Repaired}} · ran again after a tool stopped{{end}}</span></p>
{{with .Reason}}<p>{{line .}}</p>{{end}}
{{if ne .State "passed"}}{{with .Methods}}<ul>{{range .}}{{if ne .State "passed"}}<li><code>{{.ID}}</code> <span class="{{.State}}">{{word .State}}</span> {{line .Reason}}</li>{{end}}{{end}}</ul>{{end}}{{end}}
{{with .Video}}<p>Video: <code>{{.}}</code></p>{{end}}{{with .Log}}{{end}}
{{with .Pic}}<img class="pic" alt="The screen at the failure" src="{{.}}">{{end}}
{{with .Shots}}<div class="shots">{{range .}}<img alt="A picture from the flow" src="{{.}}">{{end}}</div>{{end}}
</div>{{end}}</section>{{end}}
<section><h2>Checks and build</h2><ul>{{range .R.Steps}}<li><span class="{{.State}}">{{mark .State}}</span> {{.Kind}} {{.Name}} <span class="soft">{{printf "%.0f" .Seconds}} s</span></li>{{end}}</ul>
{{with .R.Notes}}<h2>Notes of the runner</h2><ul>{{range .}}<li>{{line .}}</li>{{end}}</ul>{{end}}</section>
</main></body></html>
`))
