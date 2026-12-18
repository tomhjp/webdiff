package prs

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bradfitz/gxbm/maintner/maintpb"
)

// fakeGHAPI is a fake of the ghapi endpoint of maintner.
type fakeGHAPI struct {
	mu sync.Mutex
	// prs holds the pull requests of each repo.
	prs   map[string][]fakePR
	calls int
}

type fakePR struct {
	Number   int32
	Head     string
	State    string
	Approved bool
}

func (f *fakeGHAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	f.serve(w, req)
	return w.Result(), nil
}

func (f *fakeGHAPI) serve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Method string `json:"method"`
		Params struct {
			Repo   string `json:"repo"`
			Head   string `json:"head"`
			Number int32  `json:"number"`
		} `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	prs, ok := f.prs[req.Params.Repo]
	if !ok {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"error": `repo "` + req.Params.Repo + `" not tracked by maintner`,
		})
		return
	}
	switch req.Method {
	case "ListPRs":
		type item struct {
			Number int32  `json:"number"`
			State  string `json:"state"`
		}
		var list []item
		// The newest first, as ghapi does.
		for i := len(prs) - 1; i >= 0; i-- {
			if prs[i].Head == req.Params.Head {
				list = append(list, item{
					Number: prs[i].Number,
					State:  prs[i].State,
				})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{
			"total": len(list),
			"prs":   list,
		})
	case "GetPR":
		for _, p := range prs {
			if p.Number != req.Params.Number {
				continue
			}
			decision := ""
			if p.Approved {
				decision = "APPROVED"
			}
			json.NewEncoder(w).Encode(map[string]any{
				"number":         p.Number,
				"title":          "title of " + p.Head,
				"state":          p.State,
				"reviewDecision": decision,
			})
			return
		}
		http.Error(w, "no such PR", http.StatusNotFound)
	default:
		http.Error(w, "unknown method", http.StatusBadRequest)
	}
}

func (f *fakeGHAPI) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeGHAPI) update(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func newTestPRTracker(f *fakeGHAPI) *Tracker {
	t := New(Config{
		Maintner: "http://maintner.test",
	})
	t.client.Transport = f
	return t
}

func issueMutation(repo string, number int32, head string) *maintpb.Mutation {
	owner, name, _ := strings.Cut(repo, "/")
	gi := &maintpb.GithubIssueMutation{
		Owner:  owner,
		Repo:   name,
		Number: number,
	}
	if head != "" {
		gi.Head = &maintpb.GithubPullRequestBranch{
			Ref: head,
		}
	}
	return &maintpb.Mutation{
		GithubIssue: gi,
	}
}

func TestPRTrackerLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeGHAPI{
			prs: map[string][]fakePR{
				"tailscale/corp": {
					{Number: 1, Head: "tomhjp/a", State: "CLOSED"},
					{Number: 2, Head: "tomhjp/a", State: "OPEN"},
					{Number: 3, Head: "tomhjp/a", State: "MERGED", Approved: true},
				},
			},
		}
		tr := newTestPRTracker(f)

		got := tr.LookupOne(t.Context(), Query{Repo: "tailscale/corp", Branch: "tomhjp/a"})
		if got == nil || got.Number != 2 || got.Approved || got.State != "OPEN" {
			t.Fatalf("got %+v, want the open PR 2, not approved", got)
		}
		if got.URL() != "https://github.com/tailscale/corp/pull/2" {
			t.Errorf("URL = %q", got.URL())
		}

		// A branch with no PR, a main branch, a repo that maintner does
		// not watch, and queries with a bad branch or repo have no PR.
		for _, q := range []Query{
			{Repo: "tailscale/corp", Branch: "tomhjp/b"},
			{Repo: "tailscale/corp", Branch: "main"},
			{Repo: "someone/else", Branch: "tomhjp/c"},
			{Repo: "tailscale/corp", Branch: "-bad"},
			{Repo: "tailscale/corp", Branch: "a*"},
			{Repo: "../x", Branch: "tomhjp/a"},
		} {
			if got := tr.LookupOne(t.Context(), q); got != nil {
				t.Errorf("lookup %+v = %+v, want nil", q, got)
			}
		}

		// The second lookup uses the cache, and the tracker does not
		// ask again about the repo that maintner does not watch.
		n := f.callCount()
		tr.LookupOne(t.Context(), Query{Repo: "tailscale/corp", Branch: "tomhjp/a"})
		tr.LookupOne(t.Context(), Query{Repo: "someone/else", Branch: "tomhjp/other"})
		if got := f.callCount(); got != n {
			t.Errorf("calls = %d after cached lookups, want %d", got, n)
		}
	})
}

func TestPRTrackerMutations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeGHAPI{
			prs: map[string][]fakePR{
				"tailscale/corp": {
					{Number: 10, Head: "tomhjp/a", State: "OPEN"},
				},
			},
		}
		tr := newTestPRTracker(f)
		if got := tr.LookupOne(t.Context(), Query{Repo: "tailscale/corp", Branch: "tomhjp/a"}); got == nil || got.Approved {
			t.Fatalf("got %+v, want PR 10, not approved", got)
		}
		if got := tr.LookupOne(t.Context(), Query{Repo: "tailscale/corp", Branch: "tomhjp/b"}); got != nil {
			t.Fatalf("got %+v, want no PR", got)
		}

		// Mutations about other PRs and other repos do not cause a fetch.
		n := f.callCount()
		tr.handleMutation(issueMutation("tailscale/corp", 99, "tomhjp/zzz"))
		tr.handleMutation(issueMutation("tailscale/tailscale", 10, "tomhjp/a"))
		tr.handleMutation(&maintpb.Mutation{
			Git: &maintpb.GitMutation{},
		})
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := f.callCount(); got != n {
			t.Fatalf("calls = %d after unrelated mutations, want %d", got, n)
		}

		// A review of PR 10 changes it. The mutations of a review have
		// no head.
		f.update(func() {
			f.prs["tailscale/corp"][0].Approved = true
		})
		changed := tr.Changes()
		tr.handleMutation(issueMutation("tailscale/corp", 10, ""))
		tr.handleMutation(issueMutation("tailscale/corp", 10, ""))
		time.Sleep(prDebounce)
		synctest.Wait()
		select {
		case <-changed:
		default:
			t.Fatal("changes not signalled")
		}
		if got := tr.LookupOne(t.Context(), Query{Repo: "tailscale/corp", Branch: "tomhjp/a"}); got == nil || !got.Approved {
			t.Fatalf("got %+v, want PR 10, approved", got)
		}
		// One refresh for the two mutations: ListPRs and GetPR.
		if got := f.callCount(); got != n+2 {
			t.Errorf("calls = %d, want %d", got, n+2)
		}

		// A new PR with the branch as its head.
		f.update(func() {
			f.prs["tailscale/corp"] = append(f.prs["tailscale/corp"], fakePR{
				Number: 11,
				Head:   "tomhjp/b",
				State:  "OPEN",
			})
		})
		tr.handleMutation(issueMutation("tailscale/corp", 11, "tomhjp/b"))
		time.Sleep(prDebounce)
		synctest.Wait()
		if got := tr.LookupOne(t.Context(), Query{Repo: "tailscale/corp", Branch: "tomhjp/b"}); got == nil || got.Number != 11 {
			t.Fatalf("got %+v, want PR 11", got)
		}

		// After a failure of the tail, the next mutation refreshes all.
		tr.mu.Lock()
		tr.gap = true
		tr.mu.Unlock()
		n = f.callCount()
		tr.handleMutation(&maintpb.Mutation{
			Git: &maintpb.GitMutation{},
		})
		time.Sleep(prDebounce)
		synctest.Wait()
		if got := f.callCount(); got != n+4 {
			t.Errorf("calls = %d after the gap, want %d", got, n+4)
		}
	})
}
