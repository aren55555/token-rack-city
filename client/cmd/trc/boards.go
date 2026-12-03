// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/aren55555/token-rack-city/client/internal/board"
	"github.com/aren55555/token-rack-city/client/internal/config"
	"github.com/aren55555/token-rack-city/client/internal/index"
	"github.com/aren55555/token-rack-city/client/internal/keystore"
	"github.com/aren55555/token-rack-city/client/internal/paths"
	"github.com/aren55555/token-rack-city/client/internal/push"
	"github.com/aren55555/token-rack-city/client/internal/tty"
	"github.com/aren55555/token-rack-city/client/internal/usage"
	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
)

func configPath() (string, error) {
	h, err := paths.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, "config.toml"), nil
}

func loadConfig() (*config.Config, string, error) {
	path, err := configPath()
	if err != nil {
		return nil, "", err
	}
	c, err := config.Load(path)
	return c, path, err
}

// rpcError turns a gRPC error into a short message about a board.
func rpcError(b string, err error) error {
	if s, ok := status.FromError(err); ok {
		if s.Code() == codes.Unavailable {
			return fmt.Errorf("%s: can't reach the board: %s", b, s.Message())
		}
		return fmt.Errorf("%s: %s", b, s.Message())
	}
	return fmt.Errorf("%s: %w", b, err)
}

// pickBoard returns the board named by flag, or the only board.
func pickBoard(c *config.Config, name string) (*config.Board, error) {
	if name != "" {
		b, ok := c.Board(name)
		if !ok {
			return nil, fmt.Errorf("no board %q; boards: %s", name, boardNames(c))
		}
		return b, nil
	}
	switch len(c.Boards) {
	case 0:
		return nil, errors.New("this machine hasn't joined a board; use \"trc join <invite-url>\"")
	case 1:
		return &c.Boards[0], nil
	}
	return nil, fmt.Errorf("you're on several boards; pick one with --board (%s)", boardNames(c))
}

func boardNames(c *config.Config) string {
	var names []string
	for _, b := range c.Boards {
		names = append(names, b.Name)
	}
	return strings.Join(names, ", ")
}

func dialBoard(b *config.Board, id *keystore.Identity) (*board.Client, error) {
	return board.Dial(b.GRPC, b.TLS, id.Key)
}

// collect scans the local tool logs and saves the result.
func collect(ctx context.Context) (*index.State, index.Stats, error) {
	path, err := paths.UsageState()
	if err != nil {
		return nil, index.Stats{}, err
	}
	st, err := index.Load(path)
	if err != nil {
		return nil, index.Stats{}, err
	}
	stats := index.Scan(ctx, st, adapters()...)
	if err := ctx.Err(); err != nil {
		return nil, stats, err // don't save a partial scan
	}
	if err := st.Save(path, time.Now()); err != nil {
		return nil, stats, fmt.Errorf("saving state: %w", err)
	}
	return st, stats, nil
}

func cmdJoin(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc join", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("name", "", "your display name on this board (asked if not given)")
	backfill := fs.Bool("backfill", false, "also report usage from before this device joined, even if your identity already reported from another device")
	noPush := fs.Bool("no-push", false, "don't push usage right after joining")
	noService := fs.Bool("no-service", false, "don't install the background service (also: TRC_NO_SERVICE=1)")
	noOpen := fs.Bool("no-open", false, "don't open the board in a browser afterwards (also: TRC_NO_BROWSER=1)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: trc join [flags] <invite-url>\n\nJoins a board with an invite URL. On a second device, the board's URL is enough.")
		fs.PrintDefaults()
	}
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("expected one invite URL")
	}
	base, code, err := board.ParseURL(fs.Arg(0))
	if err != nil {
		return err
	}

	idPath, err := paths.Identity()
	if err != nil {
		return err
	}
	printBanner(stdout)
	fmt.Fprintln(stdout)
	id, err := keystore.Load(idPath)
	if errors.Is(err, keystore.ErrNoIdentity) {
		if id, err = keystore.Generate(now()); err != nil {
			return err
		}
		if err := keystore.Save(idPath, id); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Created your identity %s.\nBack it up with \"trc key export\"; there is no recovery if it's lost.\n\n", id.ID())
	} else if err != nil {
		return err
	}

	b, err := joinBoard(ctx, base, code, *name, *backfill, id, stdin, stdout, stderr)
	if err != nil {
		return err
	}
	if !*noPush {
		fmt.Fprintln(stdout)
		if err := pushBoards(ctx, []string{b.Name}, stdout, stderr); err != nil {
			return err
		}
	}
	ensureService(stdout, stderr, *noService)
	if !*noOpen && canOpenBrowser() {
		fmt.Fprintln(stdout)
		if err := openBoard(stdout, b, id, "/", false); err != nil {
			fmt.Fprintf(stderr, "warning: couldn't open the board: %v\n", err)
		}
	} else {
		fmt.Fprintf(stdout, "\nSee the board with \"trc open\".\n")
	}
	return nil
}

// joinBoard joins (or, for an existing member, reconnects to) the board at
// base and saves it in the config.
func joinBoard(ctx context.Context, base, code, name string, backfill bool, id *keystore.Identity, stdin io.Reader, stdout, stderr io.Writer) (*config.Board, error) {
	bname := board.Name(base)
	doc, err := board.Discover(ctx, base)
	if err != nil {
		return nil, err
	}
	c, err := board.Dial(doc.GRPCTarget, doc.TLS, id.Key)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	inst, err := c.Instance.GetInstance(ctx, &trcv1.GetInstanceRequest{Name: "instance"})
	if err != nil {
		return nil, rpcError(bname, err)
	}
	fmt.Fprintf(stdout, "Board: %s (%s, %s)\n", inst.GetDisplayName(), base, plural(int(inst.GetMemberCount()), "member"))

	if code != "" && name == "" {
		if name, err = askName(inst.GetDisplayName(), stdin, stdout); err != nil {
			return nil, err
		}
	}
	resp, err := c.Instance.JoinInstance(ctx, &trcv1.JoinInstanceRequest{
		Name:        "instance",
		InviteCode:  code,
		KeyChain:    id.Chain.Proto(),
		DisplayName: name,
		RequestId:   push.NewRequestID(),
	})
	if err != nil {
		return nil, rpcError(bname, err)
	}
	m := resp.GetMember()

	cfg, cfgPath, err := loadConfig()
	if err != nil {
		return nil, err
	}
	t := now()
	b := config.Board{
		Name:   bname,
		URL:    base,
		GRPC:   doc.GRPCTarget,
		TLS:    doc.TLS,
		Member: m.GetName(),
		Keys:   len(m.GetKeyChain().GetLinks()),
		Joined: t.UTC().Truncate(time.Second),
	}
	old, existed := cfg.Board(bname)
	switch {
	case backfill:
	case existed && old.Member == b.Member:
		b.Since, b.Joined = old.Since, old.Joined
	case m.GetLastReportTime() != nil:
		// The identity already reports from another device. Count only new
		// activity here, so history copied between machines isn't counted
		// twice.
		b.Since = t.UTC().Truncate(time.Hour)
	}
	cfg.Put(b)
	if err := cfg.Save(cfgPath); err != nil {
		return nil, err
	}
	role := "member"
	if m.GetOwner() {
		role = "owner"
	}
	fmt.Fprintf(stdout, "Joined as %q (%s).\n", m.GetDisplayName(), role)
	if !b.Since.IsZero() {
		fmt.Fprintf(stdout, "Your identity already reports to this board from another device, so this device counts usage from %s on.\nUse \"trc join --backfill %s\" to include its earlier usage.\n",
			b.Since.Local().Format("2006-01-02 15:04"), base)
	}
	return &b, nil
}

func askName(instance string, stdin io.Reader, stdout io.Writer) (string, error) {
	def := "me"
	if u, err := user.Current(); err == nil && u.Username != "" {
		def = u.Username
		if i := strings.LastIndexAny(def, `\`); i >= 0 {
			def = def[i+1:] // DOMAIN\user on Windows
		}
	}
	if !tty.IsTerminal(stdin) {
		return def, nil
	}
	fmt.Fprintf(stdout, "Your display name on %s [%s]: ", instance, def)
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if line = strings.TrimSpace(line); line != "" {
		return line, nil
	}
	return def, nil
}

func cmdPush(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc push", flag.ContinueOnError)
	fs.SetOutput(stderr)
	only := fs.String("board", "", "push only to this board (default: all)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var names []string
	if *only != "" {
		names = []string{*only}
	}
	return pushBoards(ctx, names, stdout, stderr)
}

// pushBoards scans local usage and pushes it to the named boards, or all.
func pushBoards(ctx context.Context, names []string, stdout, stderr io.Writer) error {
	id, _, err := loadIdentity()
	if err != nil {
		return err
	}
	cfg, cfgPath, err := loadConfig()
	if err != nil {
		return err
	}
	if len(cfg.Boards) == 0 {
		return errors.New("this machine hasn't joined a board; use \"trc join <invite-url>\"")
	}
	if names == nil {
		for _, b := range cfg.Boards {
			names = append(names, b.Name)
		}
	}
	home, err := paths.Home()
	if err != nil {
		return err
	}
	device, err := push.DeviceID(home)
	if err != nil {
		return err
	}
	st, stats, err := collect(ctx)
	if err != nil {
		return err
	}
	for _, e := range stats.Errors {
		fmt.Fprintln(stderr, "warning:", e)
	}
	totals := st.Totals()

	var failed []error
	for _, name := range names {
		b, ok := cfg.Board(name)
		if !ok {
			failed = append(failed, fmt.Errorf("no board %q", name))
			continue
		}
		res, err := pushOne(ctx, b, id, device, totals, home)
		if err != nil {
			failed = append(failed, err)
			fmt.Fprintf(stdout, "%s: push failed: %v\n", b.Name, err)
			continue
		}
		switch {
		case res.Sent == 0:
			fmt.Fprintf(stdout, "%s: up to date.\n", b.Name)
		default:
			fmt.Fprintf(stdout, "%s: sent %s.\n", b.Name, plural(res.Sent, "hour"))
		}
		if res.Old > 0 {
			fmt.Fprintf(stdout, "  %s older than the board keeps were skipped.\n", plural(res.Old, "hour"))
		}
		if res.Rejected > 0 {
			fmt.Fprintf(stderr, "warning: %s: the board already has higher counts for %s; local usage state may have been reset.\n", b.Name, plural(res.Rejected, "hour"))
		}
	}
	if err := cfg.Save(cfgPath); err != nil { // keys counts may have changed
		return err
	}
	return errors.Join(failed...)
}

// pushOne sends any key rotation the board hasn't seen, then the usage.
func pushOne(ctx context.Context, b *config.Board, id *keystore.Identity, device string, totals usage.Totals, home string) (push.Result, error) {
	statePath := push.StatePath(home, b.Name)
	st, err := push.LoadState(statePath)
	if err != nil {
		return push.Result{}, err
	}
	c, err := dialBoard(b, id)
	if err != nil {
		return push.Result{}, err
	}
	defer c.Close()
	if err := syncRotation(ctx, c, b, id); err != nil {
		return push.Result{}, err
	}
	// One signed call even when nothing changed, so a removed membership or
	// a rotated-away key shows up now rather than at the next new usage.
	_, err = c.Member.GetMember(ctx, &trcv1.GetMemberRequest{Name: b.Member})
	if err == nil {
		var res push.Result
		res, err = push.Push(ctx, c, *b, id, device, totals, st)
		if err == nil {
			st.LastPush, st.LastError = now().UTC(), ""
			return res, st.Save(statePath)
		}
	}
	st.LastError = status.Convert(err).Message()
	if serr := st.Save(statePath); serr != nil {
		return push.Result{}, serr
	}
	return push.Result{}, rpcError(b.Name, err)
}

// syncRotation tells the board about keys it hasn't seen.
func syncRotation(ctx context.Context, c *board.Client, b *config.Board, id *keystore.Identity) error {
	if b.Keys >= len(id.Chain) {
		return nil
	}
	m, err := c.Member.RotateMemberKey(ctx, &trcv1.RotateMemberKeyRequest{Name: b.Member, KeyChain: id.Chain.Proto()})
	if err != nil {
		return rpcError(b.Name, err)
	}
	b.Keys = len(m.GetKeyChain().GetLinks())
	return nil
}

func cmdLeave(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc leave", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("board", "", "the board to leave (needed if you're on several)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	id, _, err := loadIdentity()
	if err != nil {
		return err
	}
	cfg, cfgPath, err := loadConfig()
	if err != nil {
		return err
	}
	b, err := pickBoard(cfg, cmp0(*name, fs.Arg(0)))
	if err != nil {
		return err
	}
	c, err := dialBoard(b, id)
	if err != nil {
		return err
	}
	defer c.Close()
	inst, err := c.Instance.GetInstance(ctx, &trcv1.GetInstanceRequest{Name: "instance"})
	if err != nil {
		return rpcError(b.Name, err)
	}
	if err := syncRotation(ctx, c, b, id); err != nil {
		return err
	}
	if _, err := c.Member.DeleteMember(ctx, &trcv1.DeleteMemberRequest{Name: b.Member}); err != nil {
		return rpcError(b.Name, err)
	}
	home, _ := paths.Home()
	os.Remove(push.StatePath(home, b.Name))
	cfg.Remove(b.Name)
	if err := cfg.Save(cfgPath); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Left %s.", inst.GetDisplayName())
	if inst.GetLeavePolicy() == trcv1.Instance_KEEP_INACTIVE {
		fmt.Fprintln(stdout, " The board keeps your past usage, shown as inactive.")
	} else {
		fmt.Fprintln(stdout, " The board deleted your usage.")
	}
	fmt.Fprintln(stdout, "Your other devices with this identity have left too; this only removed the board from this machine's config.")
	if len(cfg.Boards) == 0 {
		fmt.Fprintln(stdout, "You're on no boards now. \"trc service uninstall\" removes the background service.")
	}
	return nil
}

func cmp0(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func cmdMembers(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc members", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("board", "", "the board (needed if you're on several)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, b, closeFn, err := connectBoard(ctx, *name)
	if err != nil {
		return err
	}
	defer closeFn()
	members, err := listMembers(ctx, c)
	if err != nil {
		return rpcError(b.Name, err)
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tMEMBER ID\tJOINED\tLAST REPORT\t")
	for _, m := range members {
		dn := m.GetDisplayName()
		if m.GetOwner() {
			dn += " (owner)"
		}
		if m.GetName() == b.Member {
			dn += " (you)"
		}
		last := "never"
		if m.GetLastReportTime() != nil {
			last = humanAge(now().Sub(m.GetLastReportTime().AsTime())) + " ago"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t\n", dn, strings.TrimPrefix(m.GetName(), "members/"),
			m.GetCreateTime().AsTime().Local().Format("2006-01-02"), last)
	}
	return tw.Flush()
}

func listMembers(ctx context.Context, c *board.Client) ([]*trcv1.Member, error) {
	var out []*trcv1.Member
	token := ""
	for {
		resp, err := c.Member.ListMembers(ctx, &trcv1.ListMembersRequest{PageSize: 1000, PageToken: token})
		if err != nil {
			return nil, err
		}
		out = append(out, resp.GetMembers()...)
		if token = resp.GetNextPageToken(); token == "" {
			return out, nil
		}
	}
}

// connectBoard loads the identity and config and connects to a board,
// sending any key rotation it hasn't seen.
func connectBoard(ctx context.Context, name string) (*board.Client, *config.Board, func(), error) {
	id, _, err := loadIdentity()
	if err != nil {
		return nil, nil, nil, err
	}
	cfg, cfgPath, err := loadConfig()
	if err != nil {
		return nil, nil, nil, err
	}
	b, err := pickBoard(cfg, name)
	if err != nil {
		return nil, nil, nil, err
	}
	c, err := dialBoard(b, id)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := syncRotation(ctx, c, b, id); err != nil {
		c.Close()
		return nil, nil, nil, err
	}
	if err := cfg.Save(cfgPath); err != nil {
		c.Close()
		return nil, nil, nil, err
	}
	return c, b, func() { c.Close() }, nil
}

const adminUsage = `usage: trc admin <command>   (owner only)

Commands:
  invite [--uses N] [--expires 168h]   Create an invite URL
  invite list                          List outstanding invites
  invite revoke <invite-id>            Revoke an invite
  remove <member>                      Remove a member, by display name or member ID
`

func cmdAdmin(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, adminUsage)
		return flag.ErrHelp
	}
	switch args[0] {
	case "invite":
		if len(args) > 1 {
			switch args[1] {
			case "list":
				return cmdInviteList(ctx, args[2:], stdout, stderr)
			case "revoke":
				return cmdInviteRevoke(ctx, args[2:], stdout, stderr)
			}
		}
		return cmdInviteCreate(ctx, args[1:], stdout, stderr)
	case "remove":
		return cmdRemove(ctx, args[1:], stdout, stderr)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, adminUsage)
		return nil
	}
	fmt.Fprint(stderr, adminUsage)
	return fmt.Errorf("unknown admin command %q", args[0])
}

func cmdInviteCreate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc admin invite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("board", "", "the board (needed if you're on several)")
	uses := fs.Int("uses", 1, "how many people can join with this invite")
	expires := fs.Duration("expires", 7*24*time.Hour, "how long the invite lasts")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, b, closeFn, err := connectBoard(ctx, *name)
	if err != nil {
		return err
	}
	defer closeFn()
	inv, err := c.Invite.CreateInvite(ctx, &trcv1.CreateInviteRequest{Invite: &trcv1.Invite{
		MaxUses:    int32(*uses),
		Expiration: &trcv1.Invite_Ttl{Ttl: durationpb.New(*expires)},
	}})
	if err != nil {
		return rpcError(b.Name, err)
	}
	fmt.Fprintf(stdout, "Invite %s (%s, expires %s). Send this link:\n\n  %s\n",
		strings.TrimPrefix(inv.GetName(), "invites/"), plural(int(inv.GetMaxUses()), "use"),
		inv.GetExpireTime().AsTime().Local().Format("Mon 2 Jan 15:04"), inv.GetUri())
	return nil
}

func cmdInviteList(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc admin invite list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("board", "", "the board (needed if you're on several)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, b, closeFn, err := connectBoard(ctx, *name)
	if err != nil {
		return err
	}
	defer closeFn()
	resp, err := c.Invite.ListInvites(ctx, &trcv1.ListInvitesRequest{PageSize: 1000})
	if err != nil {
		return rpcError(b.Name, err)
	}
	if len(resp.GetInvites()) == 0 {
		fmt.Fprintln(stdout, "No outstanding invites.")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "INVITE\tUSED\tCREATED\tEXPIRES\t")
	for _, inv := range resp.GetInvites() {
		fmt.Fprintf(tw, "%s\t%d of %d\t%s\t%s\t\n", strings.TrimPrefix(inv.GetName(), "invites/"),
			inv.GetUseCount(), inv.GetMaxUses(),
			inv.GetCreateTime().AsTime().Local().Format("2006-01-02 15:04"),
			inv.GetExpireTime().AsTime().Local().Format("2006-01-02 15:04"))
	}
	return tw.Flush()
}

func cmdInviteRevoke(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc admin invite revoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("board", "", "the board (needed if you're on several)")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: trc admin invite revoke <invite-id>")
	}
	c, b, closeFn, err := connectBoard(ctx, *name)
	if err != nil {
		return err
	}
	defer closeFn()
	id := strings.TrimPrefix(fs.Arg(0), "invites/")
	if _, err := c.Invite.DeleteInvite(ctx, &trcv1.DeleteInviteRequest{Name: "invites/" + id}); err != nil {
		return rpcError(b.Name, err)
	}
	fmt.Fprintf(stdout, "Revoked invite %s.\n", id)
	return nil
}

func cmdRemove(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc admin remove", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("board", "", "the board (needed if you're on several)")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: trc admin remove <display name or member ID>")
	}
	c, b, closeFn, err := connectBoard(ctx, *name)
	if err != nil {
		return err
	}
	defer closeFn()
	members, err := listMembers(ctx, c)
	if err != nil {
		return rpcError(b.Name, err)
	}
	m, err := findMember(members, fs.Arg(0))
	if err != nil {
		return err
	}
	if _, err := c.Member.DeleteMember(ctx, &trcv1.DeleteMemberRequest{Name: m.GetName()}); err != nil {
		return rpcError(b.Name, err)
	}
	fmt.Fprintf(stdout, "Removed %s.\n", m.GetDisplayName())
	return nil
}

// findMember finds a member by display name (ignoring case) or member ID.
func findMember(members []*trcv1.Member, who string) (*trcv1.Member, error) {
	var match []*trcv1.Member
	for _, m := range members {
		if strings.TrimPrefix(m.GetName(), "members/") == who || m.GetName() == who || strings.EqualFold(m.GetDisplayName(), who) {
			match = append(match, m)
		}
	}
	switch len(match) {
	case 0:
		return nil, fmt.Errorf("no member %q; see \"trc members\"", who)
	case 1:
		return match[0], nil
	}
	return nil, fmt.Errorf("several members are called %q; use the member ID from \"trc members\"", who)
}

// parseInterspersed parses flags that may come after positional
// arguments, e.g. "trc join URL --name Ana".
func parseInterspersed(fs *flag.FlagSet, args []string) error {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	return fs.Parse(append([]string{"--"}, pos...))
}

// printBoards shows each board's push status.
func printBoards(w io.Writer) error {
	cfg, _, err := loadConfig()
	if err != nil {
		return err
	}
	if len(cfg.Boards) == 0 {
		fmt.Fprintln(w, "Boards: none yet. Join one with \"trc join <invite-url>\".")
		return nil
	}
	home, err := paths.Home()
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "Boards")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, b := range cfg.Boards {
		st, err := push.LoadState(push.StatePath(home, b.Name))
		status := "never pushed"
		switch {
		case err != nil:
			status = err.Error()
		case st.LastError != "":
			status = "last push failed: " + st.LastError
		case !st.LastPush.IsZero():
			status = "pushed " + humanAge(now().Sub(st.LastPush)) + " ago"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t\n", b.Name, b.URL, status)
	}
	return tw.Flush()
}
