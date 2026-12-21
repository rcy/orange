package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"orange/internal/api"
	"orange/internal/client"
	"orange/internal/domain"
	"orange/internal/engine"
	"orange/internal/forge"
	"orange/internal/remote"
	"orange/internal/service"
	"orange/internal/tangled"
	"orange/internal/transcript"

	"golang.org/x/term"
)

// home is the service's home: $ORANGE_HOME, else ~/.local/state/orange.
func home() string {
	if h := os.Getenv("ORANGE_HOME"); h != "" {
		return h
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		fatalf("%v (set ORANGE_HOME)", err)
	}
	return filepath.Join(dir, ".local", "state", "orange")
}

// me is the person running the CLI.
func me() domain.Actor {
	return domain.Actor{Kind: domain.KindHuman, ID: os.Getenv("USER"), Source: "cli"}
}

// parse parses args with fs, allowing flags after positional arguments
// (`orange fire 3 revise -m "..."`), and returns the positional ones.
func parse(fs *flag.FlagSet, args []string) []string {
	var pos []string
	for {
		fs.Parse(args)
		if fs.NArg() == 0 {
			return pos
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func check(err error) {
	if err != nil {
		fatalf("%v", err)
	}
}

func runServe(args []string) {
	fs := flag.NewFlagSet("orange serve", flag.ExitOnError)
	budget := fs.String("budget", "5", "USD an agent run may spend (claude --max-budget-usd)")
	interval := fs.Duration("interval", time.Minute, "how often to check the remotes for merged branches")
	noEngine := fs.Bool("no-engine", false, "serve the API only; run no agents (for debugging)")
	claude := fs.String("claude", "claude", "the claude binary")
	tangledEvery := fs.Duration("tangled-interval", 15*time.Second, "how often to read Tangled for issues and comments")
	noTangled := fs.Bool("no-tangled", false, "don't read Tangled (issues, comments, /commands)")
	parse(fs, args)
	h := home()
	svc, err := service.Open(h)
	check(err)
	defer svc.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("orange service: home %s, socket %s", h, filepath.Join(h, api.SocketName))

	engineDone := make(chan error, 1)
	if *noEngine {
		log.Print("engine off (-no-engine): no agents will run")
		engineDone <- nil
	} else {
		if _, err := exec.LookPath(*claude); err != nil {
			fatalf("%s not found on PATH (the engine runs it); use -no-engine to serve without it", *claude)
		}
		log.Printf("engine on: budget $%s a run, checking for merges every %s", *budget, *interval)
		eng := engine.New(svc, engine.Config{Claude: *claude, Budget: *budget, Interval: *interval})
		go func() { engineDone <- eng.Run(ctx) }()
	}
	pollDone := make(chan error, 1)
	finish := make(chan struct{})
	if *noTangled {
		pollDone <- nil
	} else {
		log.Printf("reading Tangled every %s for issues assigned to orange", *tangledEvery)
		p := forge.New(svc, *tangledEvery)
		p.Finish = finish
		go func() { pollDone <- p.Run(ctx) }()
	}
	// orange shutdown: no new work; once the run in progress is done and
	// Tangled shows it, stop.
	go func() {
		select {
		case <-svc.Draining():
		case <-ctx.Done():
			return
		}
		if running := svc.Running(); len(running) > 0 {
			log.Printf("shutting down: starting no new work; waiting for %s#%d (%s) to finish", running[0].Repo, running[0].Number, running[0].Stage)
		} else {
			log.Print("shutting down: nothing in progress")
		}
		err := <-engineDone
		engineDone <- err
		close(finish)
		err = <-pollDone
		pollDone <- err
		stop()
	}()
	serveErr := api.Serve(ctx, svc)
	stop() // if the API failed, stop the engine too
	if !svc.IsDraining() {
		log.Print("stopping (waiting for any agent run in progress to be stopped)")
	}
	<-engineDone
	<-pollDone
	if serveErr != nil {
		svc.Close()
		fatalf("%v", serveErr)
	}
	log.Print("orange service stopped")
}

func runInit(args []string) {
	fs := flag.NewFlagSet("orange init", flag.ExitOnError)
	base := fs.String("base", "", "the branch work is based on (default: the remote's default branch; main for an empty repo)")
	test := fs.String("test", "", "the command that runs the repo's tests")
	pos := parse(fs, args)
	if len(pos) != 1 {
		fatalf("usage: orange init <owner/name | git-url> [-base branch] [-test command]")
	}
	rem, err := remote.Parse(pos[0])
	check(err)
	c := client.New(home())
	acct, err := c.Account()
	var e *client.Error
	if errors.As(err, &e) && e.Status == 404 {
		fatalf("orange has no account yet, and never connects to remotes with your own credentials.\nGive it one first: orange account add <handle> (then publish its key on the forge)")
	}
	check(err)
	fmt.Printf("registering %s, as %s\n", rem.Name, acct.Handle)
	fmt.Printf("  forge:   %s\n", rem.Forge)
	fmt.Printf("  remote:  %s\n", rem.URL)
	if *base != "" {
		fmt.Printf("  base:    %s (from -base)\n", *base)
	} else {
		fmt.Printf("  base:    the remote's default branch\n")
	}
	fmt.Printf("the service is cloning %s into its home (%s); a large repo takes a while...\n", rem.URL, c.Home)
	res, err := c.RegisterRepo(api.RegisterRepoRequest{Remote: pos[0], Base: *base, Test: *test})
	if err != nil {
		fatalf("failed: %v\nnothing was registered", err)
	}
	if res.Clone.Started {
		fmt.Printf("%s was empty: orange pushed a first commit on %s, as %s\n", res.Repo.URL, res.Clone.Base, res.Clone.Account)
		fmt.Printf("  into:    %s\n", res.Clone.Dir)
		fmt.Printf("  base:    %s at %s %q\n", res.Clone.Base, res.Clone.Commit, res.Clone.Subject)
		if res.Clone.DefaultBranch != "" {
			fmt.Printf("  default: %s\n", res.Clone.DefaultBranch)
		}
	} else {
		fmt.Printf("cloned %s\n", res.Repo.URL)
		fmt.Printf("  into:    %s\n", res.Clone.Dir)
		fmt.Printf("  base:    %s at %s %q\n", res.Clone.Base, res.Clone.Commit, res.Clone.Subject)
	}
	fmt.Printf("registered %s\n", res.Repo.Name)
	if res.Repo.Test != "" {
		fmt.Printf("  test:    %s\n", res.Repo.Test)
	} else {
		fmt.Printf("  test:    none yet; set one with: orange set -repo %s test \"<command>\"\n", res.Repo.Name)
	}
	fmt.Printf("  acts as: %s (key %s)\n", res.Clone.Account, acct.Fingerprint)
	if res.Clone.PushError == "" {
		fmt.Printf("  push:    ok (a dry-run push was accepted)\n")
	} else {
		fmt.Printf("  push:    REFUSED; orange can't push its work until this is fixed:\n%s\n", indentText(res.Clone.PushError, "           "))
		if res.Clone.Account != "" {
			fmt.Printf("           publish %s's key on it (orange account shows it), then: orange account check\n", res.Clone.Account)
		}
	}
}

func indentText(s, prefix string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n")
}

// runAccount is `orange account [add|login|remove|check]`: the identity this orange
// instance acts as on the forge, for every repo.
func runAccount(args []string) {
	usage := "usage:\n  orange account                 show it\n  orange account add <handle> [-forge tangled]\n  orange account login [-stdin]\n  orange account remove\n  orange account check [-repo r]"
	c := client.New(home())
	if len(args) == 0 {
		a, err := c.Account()
		var e *client.Error
		if errors.As(err, &e) && e.Status == 404 {
			fmt.Println("orange has no account, so it doesn't fetch or push (it never uses your own credentials). Give it one with: orange account add <handle>")
			return
		}
		check(err)
		fmt.Printf("orange acts as %s (%s), for every repo\n  key:     %s\n  public:  %s\n  file:    %s\n",
			a.Handle, a.Forge, a.Fingerprint, a.PublicKey, a.KeyFile)
		if a.SignedIn {
			fmt.Printf("  signed in: %s on %s\n", a.DID, a.PDS)
		} else {
			fmt.Printf("  signed in: no; orange can push, but not act on the forge (issues, comments) until: orange account login\n")
		}
		return
	}
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("orange account add", flag.ExitOnError)
		forge := fs.String("forge", "tangled", "the forge the account is on")
		pos := parse(fs, args[1:])
		if len(pos) != 1 {
			fatalf("%s", usage)
		}
		a, err := c.AddAccount(api.AccountRequest{Handle: pos[0], Forge: *forge})
		check(err)
		fmt.Printf("orange will act as %s on %s, for every repo, with a new SSH key:\n\n  %s\n\n", a.Handle, a.Forge, a.PublicKey)
		fmt.Printf("  key file:    %s (stays on this machine)\n  fingerprint: %s\n\n", a.KeyFile, a.Fingerprint)
		if a.Forge == "tangled" {
			fmt.Printf("Publish the key on the account: sign in to tangled.org as %s, open Settings → Keys, and add the key above.\n", a.Handle)
		} else {
			fmt.Printf("Publish the key above on the %s account %s.\n", a.Forge, a.Handle)
		}
		fmt.Println("Then check that the forge accepts it: orange account check")
	case "login":
		fs := flag.NewFlagSet("orange account login", flag.ExitOnError)
		stdin := fs.Bool("stdin", false, "read the app password from stdin instead of prompting")
		if len(parse(fs, args[1:])) != 0 {
			fatalf("%s", usage)
		}
		a, err := c.Account()
		check(err)
		var password string
		if *stdin || !term.IsTerminal(int(os.Stdin.Fd())) {
			line, err := bufio.NewReader(os.Stdin).ReadString('\n')
			if err != nil && line == "" {
				fatalf("no app password on stdin")
			}
			password = line
		} else {
			fmt.Fprintf(os.Stderr, "App password for %s (make one in the account's settings on its PDS): ", a.Handle)
			b, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(os.Stderr)
			check(err)
			password = string(b)
		}
		a, err = c.AccountLogin(password)
		check(err)
		fmt.Printf("signed in to %s: %s on %s\nThe app password is kept in orange's home (0600) for it to sign in with; orange account remove deletes it.\n", a.Handle, a.DID, a.PDS)
	case "remove":
		if len(args) != 1 {
			fatalf("%s", usage)
		}
		a, err := c.RemoveAccount()
		check(err)
		fmt.Printf("orange no longer acts as %s; its key (%s) is deleted.\n", a.Handle, a.Fingerprint)
		fmt.Println("Until it has another account, orange doesn't fetch or push at all (it never uses your own credentials), so items wait.")
		fmt.Printf("If you published that key on %s, remove it there too. Give orange its account with: orange account add <handle>\n", a.Handle)
	case "check":
		fs := flag.NewFlagSet("orange account check", flag.ExitOnError)
		repo := fs.String("repo", "", "check this repo only")
		if len(parse(fs, args[1:])) != 0 {
			fatalf("%s", usage)
		}
		checks, err := c.CheckPush(*repo)
		check(err)
		if len(checks) == 0 {
			fmt.Println("no repos yet (orange init <remote>)")
			return
		}
		failed := false
		for _, ch := range checks {
			if ch.OK {
				fmt.Printf("%s: ok, orange can push\n", ch.Repo)
				continue
			}
			failed = true
			fmt.Printf("%s: REFUSED\n%s\n", ch.Repo, indentText(ch.Error, "  "))
		}
		if failed {
			os.Exit(1)
		}
	default:
		fatalf("%s", usage)
	}
}

func runRepos(args []string) {
	fs := flag.NewFlagSet("orange repos", flag.ExitOnError)
	parse(fs, args)
	repos, err := client.New(home()).Repos()
	check(err)
	if len(repos) == 0 {
		fmt.Println("no repos; register one with 'orange init owner/name'")
	}
	for _, r := range repos {
		fmt.Printf("%s\n  remote:  %s\n  base:    %s\n  clone:   %s\n", r.Name, r.URL, r.Base, r.Dir)
		if r.Test != "" {
			fmt.Printf("  test:    %s\n", r.Test)
		}
	}
}

func runNew(args []string) {
	fs := flag.NewFlagSet("orange new", flag.ExitOnError)
	repoFlag := fs.String("repo", "", "the repo (see 'orange help')")
	title := fs.String("t", "", "the title; without it, $EDITOR opens")
	body := fs.String("m", "", "the description, with -t")
	parse(fs, args)
	c := client.New(home())
	repo := resolveRepo(c, *repoFlag)
	if *title == "" {
		text, err := editText(newTemplate(repo))
		check(err)
		*title, *body = splitTitle(text)
		if *title == "" {
			fatalf("empty description; nothing created")
		}
	}
	it, err := c.CreateItem(repo, *title, *body, me())
	check(err)
	fmt.Printf("created %s#%d %q (%s); 'orange show %d' to see it\n", it.Repo, it.Number, it.Title, it.State, it.Number)
	if it.Link != nil && it.Link.URL != "" {
		fmt.Printf("it's an issue on Tangled, assigned to orange: %s\n", it.Link.URL)
	}
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("orange status", flag.ExitOnError)
	repoFlag := fs.String("repo", "", "show only this repo")
	parse(fs, args)
	c := client.New(home())
	repos, err := c.Repos()
	check(err)
	if len(repos) == 0 {
		fmt.Println("no repos; register one with 'orange init owner/name'")
		return
	}
	items, err := c.Items(service.Filter{Repo: *repoFlag})
	check(err)
	byRepo := map[string][]service.Item{}
	for _, it := range items {
		byRepo[it.Repo] = append(byRepo[it.Repo], it)
	}
	var waiting []string
	for _, r := range repos {
		if *repoFlag != "" && r.Name != *repoFlag {
			continue
		}
		its := byRepo[r.Name]
		fmt.Printf("%s (%d)\n", r.Name, len(its))
		for _, it := range its {
			owner := it.Owner
			if owner == "" {
				owner = "-"
			}
			fmt.Printf("  #%-4d %-14s %-7s %s%s\n", it.Number, it.State, owner, it.Title, detail(it))
			if it.Waiting {
				waiting = append(waiting, fmt.Sprintf("  %s#%d %s: %s, then fire %s",
					it.Repo, it.Number, it.State, it.Hint, strings.Join(it.Signals, " or ")))
			}
		}
	}
	fmt.Println()
	if len(waiting) == 0 {
		fmt.Println("nothing waiting for you")
		return
	}
	fmt.Printf("%d waiting for you:\n%s\n", len(waiting), strings.Join(waiting, "\n"))
}

// detail is what status adds to an item's line: which step of a split it
// is, and the run in progress, the branch waiting for review, or where a
// split is.
func detail(it service.Item) string {
	var out string
	if it.Parent != nil {
		out = fmt.Sprintf("   (step %d/%d of #%d)", it.Step, it.Steps, it.Parent.Number)
	}
	for _, r := range it.Runs {
		if r.Running {
			return out + fmt.Sprintf("   (%s run %s: orange run %s -f)", r.Stage, r.ID.String()[:8], r.ID.String()[:8])
		}
	}
	switch {
	case it.State == "code-review" && it.Branch != nil:
		out += fmt.Sprintf("   (%s @ %s)", it.Branch.Name, it.Branch.HeadSHA[:min(7, len(it.Branch.HeadSHA))])
	case it.State == "split" && len(it.Children) > 0:
		c := it.Children[len(it.Children)-1]
		out += fmt.Sprintf("   (on step %d/%d: #%d, %s)", c.Step, it.Steps, c.Number, c.State)
	}
	return out
}

func runShow(args []string) {
	fs := flag.NewFlagSet("orange show", flag.ExitOnError)
	repoFlag := fs.String("repo", "", "the repo (see 'orange help')")
	pos := parse(fs, args)
	if len(pos) != 1 {
		fatalf("usage: orange show N")
	}
	c := client.New(home())
	repo, n := itemRef(c, *repoFlag, pos[0])
	it, err := c.Item(repo, n)
	check(err)
	fmt.Print(service.Markdown(it))
}

func runFire(args []string) {
	fs := flag.NewFlagSet("orange fire", flag.ExitOnError)
	repoFlag := fs.String("repo", "", "the repo (see 'orange help')")
	note := fs.String("m", "", "a note recorded with the move (feedback with revise, answers with retry)")
	expect := fs.String("expect", "", "fail unless the item is in this state")
	as := fs.String("as", domain.KindHuman, "fire as human or engine (engine: to drive the engine's states by hand)")
	pos := parse(fs, args)
	if len(pos) != 2 {
		fatalf("usage: orange fire N <signal> [-m note] [-expect state] [-as engine]")
	}
	c := client.New(home())
	repo, n := itemRef(c, *repoFlag, pos[0])
	by := me()
	if *as != domain.KindHuman {
		by = domain.Actor{Kind: *as, ID: os.Getenv("USER"), Source: "cli"}
	}
	fire(c, repo, n, pos[1], *note, *expect, by)
}

// fire fires signal on item n of repo, with note (if any) as a section,
// and prints the move.
func fire(c *client.Client, repo string, n int, signal, note, expect string, by domain.Actor) {
	req := api.FireRequest{Repo: repo, Number: n, Signal: signal, ExpectState: expect, Actor: &by}
	if note != "" {
		req.Note = &domain.Section{Kind: noteKind(signal), Body: note}
	}
	it, err := c.Fire(req)
	check(err)
	last := it.History[len(it.History)-1]
	fmt.Printf("%s#%d: %s --%s--> %s\n", it.Repo, it.Number, last.From, last.Signal, last.To)
}

// runShortcut is `orange approve|revise|retry N`: fire signal as you. For
// revise and retry (askNote), the note (your feedback or answers) comes
// from -m, or else from $EDITOR, which shows the item for reference; an
// empty note cancels. With an -m, approve records it too.
func runShortcut(signal string, askNote bool, args []string) {
	fs := flag.NewFlagSet("orange "+signal, flag.ExitOnError)
	repoFlag := fs.String("repo", "", "the repo (see 'orange help')")
	note := fs.String("m", "", "the "+noteKind(signal)+" to record with it")
	pos := parse(fs, args)
	if len(pos) != 1 {
		fatalf("usage: orange %s N [-m %s]", signal, noteKind(signal))
	}
	c := client.New(home())
	repo, n := itemRef(c, *repoFlag, pos[0])
	if askNote && *note == "" {
		it, err := c.Item(repo, n)
		check(err)
		text, err := editText(noteTemplate(it, signal))
		check(err)
		text, _, _ = strings.Cut(text, scissors)
		if *note = strings.TrimSpace(text); *note == "" {
			fatalf("empty %s; nothing fired", noteKind(signal))
		}
	}
	fire(c, repo, n, signal, *note, "", me())
}

// noteTemplate is what $EDITOR opens for revise and retry: room for the
// note above the scissors line, and the item below it for reference.
func noteTemplate(it service.Item, signal string) string {
	return "\n\n" + scissors + "\n" +
		"# Your " + noteKind(signal) + " for " + it.Repo + "#" + strconv.Itoa(it.Number) + ", sent with '" + signal + "'.\n" +
		"# Write it above the line; everything from the line down is ignored, and\n" +
		"# an empty " + noteKind(signal) + " fires nothing. The item, for reference:\n\n" +
		service.Markdown(it)
}

// noteKind is the kind of section a note becomes with signal.
func noteKind(signal string) string {
	switch signal {
	case "revise":
		return "feedback"
	case "retry":
		return "answers"
	}
	return "note"
}

// itemRef reads an item argument: N in the resolved repo, or repo#N.
func itemRef(c *client.Client, repoFlag, arg string) (string, int) {
	if strings.Contains(arg, "#") {
		repo, n, err := api.ParseRef(arg)
		check(err)
		return repo, n
	}
	n, err := strconv.Atoi(arg)
	if err != nil || n < 1 {
		fatalf("%q is not an item number", arg)
	}
	return resolveRepo(c, repoFlag), n
}

// resolveRepo picks the repo a command is about: flag if set, else the
// registered repo whose remote is the current checkout's origin, else the
// only registered repo.
func resolveRepo(c *client.Client, flag string) string {
	if flag != "" {
		return flag
	}
	repos, err := c.Repos()
	check(err)
	if origin, err := exec.Command("git", "remote", "get-url", "origin").Output(); err == nil {
		for _, r := range repos {
			if sameRemote(string(origin), r.URL) {
				return r.Name
			}
		}
	}
	switch len(repos) {
	case 0:
		fatalf("no repos; register one with 'orange init owner/name'")
	case 1:
		return repos[0].Name
	}
	var names []string
	for _, r := range repos {
		names = append(names, r.Name)
	}
	fatalf("which repo? use -repo (registered: %s)", strings.Join(names, ", "))
	return ""
}

// sameRemote reports whether two git remotes name the same repo, allowing
// for a .git suffix, a trailing slash, and Tangled's https and ssh forms.
func sameRemote(a, b string) bool { return normRemote(a) == normRemote(b) }

func normRemote(u string) string {
	u = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(u), "/"), ".git")
	for _, p := range []string{"https://tangled.org/", "https://tangled.sh/", "ssh://git@tangled.org/", "git@tangled.org:"} {
		if rest, ok := strings.CutPrefix(u, p); ok {
			return "tangled:" + strings.TrimPrefix(rest, "@")
		}
	}
	return u
}

// scissors ends what `orange new` reads from the editor, like git's.
const scissors = "# ------------------------ >8 ------------------------"

func newTemplate(repo string) string {
	return "\n\n" + scissors + `
# New item in ` + repo + `. Write its title on the first line, then a
# blank line, then the description (markdown). Everything from the
# scissors line down is ignored; an empty title creates nothing.
`
}

// splitTitle reads an edited item: the text above the scissors line, whose
// first non-blank line (without leading #s) is the title and the rest the
// body.
func splitTitle(text string) (title, body string) {
	text, _, _ = strings.Cut(text, scissors)
	text = strings.TrimSpace(text)
	first, rest, _ := strings.Cut(text, "\n")
	return strings.TrimSpace(strings.TrimLeft(first, "# ")), strings.TrimSpace(rest)
}

// editText opens $EDITOR (default vi) on a temp file holding initial and
// returns what was saved.
func editText(initial string) (string, error) {
	f, err := os.CreateTemp("", "orange-*.md")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(initial); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	editor := os.Getenv("EDITOR")
	if editor == "" {
		editor = "vi"
	}
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "sh", f.Name())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("editor %q: %w", editor, err)
	}
	data, err := os.ReadFile(f.Name())
	return string(data), err
}

// runSQL runs sqlite3, read-only, on the service's event store: the
// interactive shell with no arguments, else args as its SQL and dot
// commands. Read-only keeps the service the only writer; the store is in
// WAL mode, so reading it while the service runs is safe.
func runSQL(args []string) {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		fmt.Print(`usage: orange sql [sql or .command ...]

runs sqlite3 (read-only) on the service's event store, $ORANGE_HOME/orange.db;
with no arguments, an interactive shell. For example:

  orange sql .schema
  orange sql "select sequence, datetime(recorded_at, 'unixepoch', 'localtime') as at, event_type, event_json from events"
`)
		return
	}
	bin, err := exec.LookPath("sqlite3")
	if err != nil {
		fatalf("sqlite3 not found on PATH")
	}
	db := filepath.Join(home(), "orange.db")
	if _, err := os.Stat(db); err != nil {
		fatalf("no event store at %s (has 'orange serve' run with this ORANGE_HOME?)", db)
	}
	argv := append([]string{"sqlite3", "-readonly", "-header", "-column", db}, args...)
	check(syscall.Exec(bin, argv, os.Environ())) // only returns on failure
}

// runEvents prints the event log, one event per line, and with -f keeps
// following it.
func runEvents(args []string) {
	fs := flag.NewFlagSet("orange events", flag.ExitOnError)
	since := fs.Int64("since", 0, "start after this sequence number")
	follow := fs.Bool("f", false, "keep printing events as they're recorded")
	output := fs.Bool("output", false, "include agents' messages (RunOutput)")
	parse(fs, args)
	err := client.New(home()).Events(client.EventsOptions{Since: *since, Follow: *follow, Output: *output}, func(r client.Record) error {
		fmt.Printf("%-5d %s  %-15s %s  %s\n", r.Seq, r.At.Local().Format("2006-01-02 15:04:05"), r.Type, r.AggregateID.String()[:8], r.Event)
		return nil
	})
	check(err)
}

// runRuns lists an item's agent runs.
func runRuns(args []string) {
	fs := flag.NewFlagSet("orange runs", flag.ExitOnError)
	repoFlag := fs.String("repo", "", "the repo (see 'orange help')")
	pos := parse(fs, args)
	if len(pos) != 1 {
		fatalf("usage: orange runs N")
	}
	c := client.New(home())
	repo, n := itemRef(c, *repoFlag, pos[0])
	it, err := c.Item(repo, n)
	check(err)
	if len(it.Runs) == 0 {
		fmt.Printf("%s#%d has no runs yet\n", it.Repo, it.Number)
		return
	}
	for _, r := range it.Runs {
		fmt.Printf("%s  %-9s %s  %s\n", r.ID.String()[:8], r.Stage, r.Started.Local().Format("2006-01-02 15:04"), service.RunSummary(r))
	}
}

// runRun prints an agent run's transcript: readable by default, the
// stream-json messages with -raw, and with -f, it follows a run still
// going until it finishes.
func runRun(args []string) {
	fs := flag.NewFlagSet("orange run", flag.ExitOnError)
	raw := fs.Bool("raw", false, "print the agent's stream-json messages as recorded")
	follow := fs.Bool("f", false, "if the run is still going, keep printing until it finishes")
	showInput := fs.Bool("input", false, "also print the prompt and the item the agent was given")
	pos := parse(fs, args)
	if len(pos) != 1 {
		fatalf("usage: orange run <id> [-raw] [-f] [-input]   (id: from 'orange runs N'; 8 characters will do)")
	}
	c := client.New(home())
	t, err := c.Transcript(pos[0])
	check(err)
	if !*raw {
		fmt.Printf("run %s: %s on %s, started %s (%s)\n", t.Run.ID.String()[:8], t.Run.Stage, t.Item,
			t.Run.Started.Local().Format("2006-01-02 15:04"), service.RunSummary(t.Run))
		if *showInput {
			fmt.Printf("\n── prompt\n%s\n── input\n%s\n", strings.TrimSpace(t.Started.Prompt), strings.TrimSpace(t.Started.Input))
		}
		fmt.Println()
	}
	show := func(m domain.RunOutput) {
		if *raw {
			fmt.Println(string(m.Message))
			return
		}
		for _, l := range transcript.Lines(m.Message, m.Truncated, m.Bytes) {
			fmt.Println(l)
		}
	}
	for _, m := range t.Messages {
		show(m)
	}
	if !*follow || !t.Run.Running {
		if t.Finished != nil && t.Finished.Error != "" && !*raw {
			fmt.Printf("\nerror: %s\n", t.Finished.Error)
		}
		return
	}
	errDone := errors.New("run finished")
	err = c.Events(client.EventsOptions{Since: t.Run.LastSeq, Follow: true, Output: true}, func(r client.Record) error {
		if r.AggregateID != t.Run.ID {
			return nil
		}
		switch r.Type {
		case "RunOutput":
			var m domain.RunOutput
			if err := json.Unmarshal(r.Event, &m); err != nil {
				return err
			}
			show(m)
		case "RunFinished":
			var f domain.RunFinished
			json.Unmarshal(r.Event, &f)
			if !*raw {
				fmt.Printf("\n── finished: %s, $%.2f", f.Outcome, f.CostUSD)
				if f.Error != "" {
					fmt.Printf(": %s", f.Error)
				}
				fmt.Println()
			}
			return errDone
		}
		return nil
	})
	if !errors.Is(err, errDone) {
		check(err)
	}
}

// runSet sets a field: `orange set N key value` an item's (title, test,
// base), `orange set key value` the repo's (base, test).
func runSet(args []string) {
	fs := flag.NewFlagSet("orange set", flag.ExitOnError)
	repoFlag := fs.String("repo", "", "the repo (see 'orange help')")
	pos := parse(fs, args)
	c := client.New(home())
	switch len(pos) {
	case 2:
		repo := resolveRepo(c, *repoFlag)
		r, err := c.SetRepoField(repo, pos[0], pos[1])
		check(err)
		fmt.Printf("%s: %s = %q\n", r.Name, pos[0], pos[1])
	case 3:
		repo, n := itemRef(c, *repoFlag, pos[0])
		it, err := c.SetItemField(repo, n, pos[1], pos[2], me())
		check(err)
		fmt.Printf("%s#%d: %s = %q\n", it.Repo, it.Number, pos[1], pos[2])
	default:
		fatalf("usage: orange set [-repo r] [N] key value\n  repo keys: base, test\n  item keys: title, test, base (an empty test or base uses the repo's)")
	}
}

// runPrompt edits a repo's prompt for a stage in $EDITOR, starting from its
// current one (its own, or the default); -show prints it, -default resets it.
func runPrompt(args []string) {
	fs := flag.NewFlagSet("orange prompt", flag.ExitOnError)
	repoFlag := fs.String("repo", "", "the repo (see 'orange help')")
	show := fs.Bool("show", false, "print the prompt instead of editing it")
	reset := fs.Bool("default", false, "go back to the default prompt")
	pos := parse(fs, args)
	if len(pos) != 1 || engine.DefaultPrompt(pos[0]) == "" {
		fatalf("usage: orange prompt [-repo r] plan|implement [-show | -default]")
	}
	stage := pos[0]
	c := client.New(home())
	r, err := c.Repo(resolveRepo(c, *repoFlag))
	check(err)
	current, own := r.Prompts[stage], true
	if current == "" {
		current, own = engine.DefaultPrompt(stage), false
	}
	switch {
	case *show:
		if !own {
			fmt.Printf("(%s uses the default %s prompt)\n\n", r.Name, stage)
		}
		fmt.Print(current)
	case *reset:
		_, err := c.SetPrompt(r.Name, stage, "")
		check(err)
		fmt.Printf("%s: %s prompt is the default again\n", r.Name, stage)
	default:
		text, err := editText(current)
		check(err)
		if strings.TrimSpace(text) == strings.TrimSpace(current) {
			fmt.Println("unchanged")
			return
		}
		if strings.TrimSpace(text) == "" {
			fatalf("empty prompt; nothing changed (use -default to go back to the default)")
		}
		_, err = c.SetPrompt(r.Name, stage, text)
		check(err)
		fmt.Printf("%s: %s prompt set\n", r.Name, stage)
	}
}

// runTangled is `orange tangled probe <owner/name> [-yes]`: check, as
// orange's account, everything orange does on a Tangled repo.
func runTangled(args []string) {
	usage := "usage: orange tangled probe <owner/name> [-yes]"
	if len(args) == 0 || args[0] != "probe" {
		fatalf("%s", usage)
	}
	fs := flag.NewFlagSet("orange tangled probe", flag.ExitOnError)
	yes := fs.Bool("yes", false, "don't ask first")
	pos := parse(fs, args[1:])
	if len(pos) != 1 {
		fatalf("%s", usage)
	}
	c := client.New(home())
	a, err := c.Account()
	check(err)
	fmt.Printf("This probes %s as %s. It writes there:\n", pos[0], a.Handle)
	fmt.Println("  an issue \"orange probe …\" assigned to the account, a comment on it,")
	fmt.Printf("  a label %s (defined, added to the issue, removed), then it closes the issue.\n", tangled.ProbeLabel)
	if !*yes {
		fmt.Print("Go ahead? [y/N] ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Println("nothing done")
			return
		}
	}
	fmt.Println("probing (a write is read back through Tangled's index, which can take a few seconds)...")
	steps, err := c.ProbeTangled(pos[0])
	check(err)
	failed := false
	for _, s := range steps {
		mark := "ok  "
		if !s.OK {
			mark, failed = "FAIL", true
		}
		seen := ""
		if s.Seen > 0 {
			seen = fmt.Sprintf(", seen in the index after %s", s.Seen)
		}
		fmt.Printf("%s %-36s %s (%s%s)\n", mark, s.Name, s.Detail, s.Took, seen)
	}
	if failed {
		os.Exit(1)
	}
}

// runShutdown asks the service to stop once the run in progress is done.
func runShutdown(args []string) {
	fs := flag.NewFlagSet("orange shutdown", flag.ExitOnError)
	parse(fs, args)
	res, err := client.New(home()).Shutdown()
	check(err)
	if len(res.Running) == 0 {
		fmt.Println("orange is stopping: nothing is in progress")
		return
	}
	fmt.Println("orange is stopping once this is done (it starts no new work meanwhile):")
	for _, r := range res.Running {
		fmt.Printf("  %s#%d %s: %s, running for %s\n", r.Repo, r.Number, r.Title, r.Stage, time.Since(r.Started).Round(time.Second))
	}
}
