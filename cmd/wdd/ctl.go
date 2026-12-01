package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"connectrpc.com/connect"
	hubv1 "github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1"
	"github.com/tomhjp/webdiff/gen/webdiff/hub/v1alpha1/hubv1alpha1connect"
	"google.golang.org/protobuf/proto"
)

const ctlUsage = `usage: wdd ctl -hub <url> <command> [args]

commands:
  home                                  show the home view
  diff [flags] <repos|worktrees>/<name> show the diff view
  select <repos|worktrees>/<name> [<excluded change>...]
                                        save the selection of a checkout
  watch                                 show the events
`

func ctl(args []string) error {
	fs := flag.NewFlagSet("ctl", flag.ExitOnError)
	hubURL := fs.String("hub", "http://127.0.0.1:9420", "base URL of the hub service")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, ctlUsage)
		fs.PrintDefaults()
	}
	fs.Parse(args)
	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(2)
	}
	c := hubv1alpha1connect.NewHubServiceClient(http.DefaultClient, *hubURL)
	ctx := context.Background()
	rest := fs.Args()[1:]
	switch fs.Arg(0) {
	case "home":
		hfs := flag.NewFlagSet("home", flag.ExitOnError)
		dump := hfs.String("dump", "", "also write the Home as binary proto to this file")
		hfs.Parse(rest)
		resp, err := c.GetHome(ctx, connect.NewRequest(&hubv1.GetHomeRequest{}))
		if err != nil {
			return err
		}
		if *dump != "" {
			b, err := proto.Marshal(resp.Msg.GetHome())
			if err != nil {
				return err
			}
			if err := os.WriteFile(*dump, b, 0600); err != nil {
				return err
			}
		}
		printHome(os.Stdout, resp.Msg.GetHome())
	case "diff":
		dfs := flag.NewFlagSet("diff", flag.ExitOnError)
		exclude := dfs.String("exclude", "", "comma-separated changes to exclude (SHAs, \"working\"); not set uses the saved selection")
		commit := dfs.String("commit", "", "show one commit (the commit view)")
		full := dfs.Bool("full", false, "full context")
		cols := dfs.Int("cols", 120, "width")
		color := dfs.Bool("color", false, "show the colors")
		dump := dfs.String("dump", "", "also write the DiffView as binary proto to this file (for the snapshot tests of the clients)")
		dfs.Parse(rest)
		ref, err := parseRef(dfs.Arg(0))
		if err != nil {
			return err
		}
		req := &hubv1.GetDiffRequest{
			Ref:         ref,
			FullContext: *full,
			Columns:     int32(*cols),
		}
		switch {
		case *commit != "":
			req.View = &hubv1.GetDiffRequest_CommitSha{
				CommitSha: *commit,
			}
		case dfs.Lookup("exclude") != nil && isSet(dfs, "exclude"):
			req.View = &hubv1.GetDiffRequest_Selection{
				Selection: &hubv1.Selection{
					Excluded: splitList(*exclude),
				},
			}
		}
		resp, err := c.GetDiff(ctx, connect.NewRequest(req))
		if err != nil {
			return err
		}
		if *dump != "" {
			b, err := proto.Marshal(resp.Msg.GetDiff())
			if err != nil {
				return err
			}
			if err := os.WriteFile(*dump, b, 0600); err != nil {
				return err
			}
		}
		printDiff(os.Stdout, resp.Msg.GetDiff(), *color)
	case "select":
		if len(rest) < 1 {
			return errors.New("usage: select <kind>/<name> [<excluded>...]")
		}
		ref, err := parseRef(rest[0])
		if err != nil {
			return err
		}
		_, err = c.SaveSelection(ctx, connect.NewRequest(&hubv1.SaveSelectionRequest{
			Ref: ref,
			Selection: &hubv1.Selection{
				Excluded: rest[1:],
			},
		}))
		return err
	case "watch":
		stream, err := c.Watch(ctx, connect.NewRequest(&hubv1.WatchRequest{}))
		if err != nil {
			return err
		}
		for stream.Receive() {
			fmt.Println(stream.Msg())
		}
		return stream.Err()
	default:
		fs.Usage()
		os.Exit(2)
	}
	return nil
}

func isSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		set = set || f.Name == name
	})
	return set
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func parseRef(s string) (*hubv1.CheckoutRef, error) {
	kind, name, ok := strings.Cut(s, "/")
	if !ok || name == "" {
		return nil, fmt.Errorf("checkout %q is not <repos|worktrees>/<name>", s)
	}
	ref := &hubv1.CheckoutRef{
		Name: name,
	}
	switch kind {
	case "repos":
		ref.Kind = hubv1.CheckoutKind_CHECKOUT_KIND_REPO
	case "worktrees":
		ref.Kind = hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE
	default:
		return nil, fmt.Errorf("checkout kind %q is not repos or worktrees", kind)
	}
	return ref, nil
}

func refString(r *hubv1.CheckoutRef) string {
	if r.GetKind() == hubv1.CheckoutKind_CHECKOUT_KIND_WORKTREE {
		return "worktrees/" + r.GetName()
	}
	return "repos/" + r.GetName()
}

func stats(s *hubv1.Summary) string {
	if s.GetFiles() == 0 {
		return ""
	}
	return fmt.Sprintf("%d files +%d -%d", s.GetFiles(), s.GetInsertions(), s.GetDeletions())
}

func printHome(w io.Writer, h *hubv1.Home) {
	fmt.Fprintf(w, "%s (%s)\n", h.GetRootName(), h.GetRootDisplayPath())
	printSessions := func(rows []*hubv1.SessionRow, indent string) {
		for _, s := range rows {
			state := ""
			if s.GetSpinning() {
				state = " (working)"
			}
			fmt.Fprintf(w, "%s- %s%s\n", indent, s.GetDescription(), state)
		}
	}
	for _, c := range h.GetOnMain() {
		fmt.Fprintf(w, "%-30s %-20s %s\n", c.GetLabel(), c.GetBranchLabel(), stats(c.GetAllChanges()))
		printSessions(c.GetSessions(), "    ")
	}
	if len(h.GetRepos()) > 0 {
		fmt.Fprintln(w, "\nrepos")
		for _, r := range h.GetRepos() {
			fmt.Fprintf(w, "  %s\n", r.GetName())
			printSessions(r.GetSessions(), "    ")
		}
	}
	if len(h.GetWorktreeGroups()) > 0 {
		fmt.Fprintln(w, "\nworktrees")
		for _, g := range h.GetWorktreeGroups() {
			fmt.Fprintf(w, "  %s\n", g.GetTitle())
			for _, c := range g.GetWorktrees() {
				dirty := ""
				if c.GetDirty() {
					dirty = " ●"
				}
				fmt.Fprintf(w, "    %-26s %d commits%s  %s  [%s]\n", c.GetLabel(), c.GetCommitCount(), dirty, stats(c.GetAllChanges()), refString(c.GetRef()))
				printSessions(c.GetSessions(), "      ")
			}
		}
	}
	if len(h.GetOtherSessions()) > 0 {
		fmt.Fprintln(w, "\nother sessions")
		printSessions(h.GetOtherSessions(), "  ")
	}
}

func printDiff(w io.Writer, d *hubv1.DiffView, color bool) {
	hd := d.GetHeading()
	fmt.Fprintf(w, "%s  %s  %s\n", hd.GetTitle(), hd.GetBranch(), stats(hd.GetStats()))
	fmt.Fprintf(w, "base %.12s  head %.12s  snapshot %.12s\n", d.GetBaseSha(), d.GetHeadSha(), d.GetSnapshotSha())
	if d.GetSelectionReset() != "" {
		fmt.Fprintf(w, "selection reset: %s\n", d.GetSelectionReset())
	}
	fmt.Fprintln(w, "changes:")
	for _, c := range d.GetChoices() {
		mark := "[ ]"
		if c.GetSelected() {
			mark = "[x]"
		}
		if !c.GetEnabled() {
			mark = "[-]"
		}
		fmt.Fprintf(w, "  %s %s  %s\n", mark, c.GetLabel(), stats(c.GetSummary()))
	}
	if s := d.GetSession(); s != nil {
		fmt.Fprintf(w, "session: %s (running %v)\n", s.GetLabel(), s.GetRunning())
	}
	if g := d.GetGithub(); g != nil {
		fmt.Fprintf(w, "github: %s branch %q full view %v\n", g.GetRepo(), g.GetBranch(), g.GetFullView())
	}
	for _, m := range d.GetCommitMessages() {
		fmt.Fprintf(w, "\ncommit %s\nAuthor: %s\n\n%s\n", m.GetSha(), m.GetAuthor(), indent(m.GetBody()))
	}
	if d.GetEmptyMessage() != "" {
		fmt.Fprintf(w, "\n%s\n", d.GetEmptyMessage())
	}
	for _, f := range d.GetFiles() {
		fmt.Fprintf(w, "\n=== %s (+%d -%d)\n", f.GetHeading(), f.GetAdded(), f.GetRemoved())
		for _, l := range f.GetLines() {
			kind := map[hubv1.DiffLineKind]string{
				hubv1.DiffLineKind_DIFF_LINE_KIND_ADD:         "+",
				hubv1.DiffLineKind_DIFF_LINE_KIND_DELETE:      "-",
				hubv1.DiffLineKind_DIFF_LINE_KIND_CONTEXT:     " ",
				hubv1.DiffLineKind_DIFF_LINE_KIND_DECORATION:  "~",
				hubv1.DiffLineKind_DIFF_LINE_KIND_FILE_ANCHOR: "@",
			}[l.GetKind()]
			fmt.Fprintf(w, "%s %4s %4s %s%s\n", kind, num(l.GetOldLine()), num(l.GetNewLine()), runs(l.GetGutter(), color), runs(l.GetCode(), color))
		}
	}
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(s, "\n", "\n    ")
}

func num(n int32) string {
	if n == 0 {
		return "."
	}
	return fmt.Sprint(n)
}

// runs returns the text of a line, with ANSI colors if color is set.
func runs(l *hubv1.StyledLine, color bool) string {
	var b strings.Builder
	for _, r := range l.GetRuns() {
		if !color || r.GetStyle() == nil {
			b.WriteString(r.GetText())
			continue
		}
		st := r.GetStyle()
		var sgr []string
		if st.GetBold() {
			sgr = append(sgr, "1")
		}
		if st.GetFaint() {
			sgr = append(sgr, "2")
		}
		if st.GetItalic() {
			sgr = append(sgr, "3")
		}
		if st.GetUnderline() {
			sgr = append(sgr, "4")
		}
		if st.GetStrike() {
			sgr = append(sgr, "9")
		}
		sgr = append(sgr, colorSGR(st.GetFg(), "38")...)
		sgr = append(sgr, colorSGR(st.GetBg(), "48")...)
		fmt.Fprintf(&b, "\x1b[%sm%s\x1b[0m", strings.Join(sgr, ";"), r.GetText())
	}
	return b.String()
}

func colorSGR(c *hubv1.Color, base string) []string {
	switch v := c.GetValue().(type) {
	case *hubv1.Color_Indexed:
		return []string{base, "5", fmt.Sprint(v.Indexed)}
	case *hubv1.Color_Rgb:
		return []string{base, "2", fmt.Sprint(v.Rgb >> 16 & 0xff), fmt.Sprint(v.Rgb >> 8 & 0xff), fmt.Sprint(v.Rgb & 0xff)}
	}
	return nil
}
