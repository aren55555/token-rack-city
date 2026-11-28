// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/keystore"
	"github.com/aren55555/token-rack-city/client/internal/paths"
	"github.com/aren55555/token-rack-city/client/internal/tty"
)

const keyUsage = `usage: trc key <command>

Commands:
  show               Show your identity and current key
  rotate             Replace your key with a new one; your identity stays the same
  export             Write your identity to a passphrase-protected file
  import             Use an identity or key from a file, stdin or a password manager
  receive <board>    On a new machine: receive your identity through a board
  send <code>        On a machine with your identity: send it to a receiving machine
`

// now is replaceable in tests.
var now = time.Now

func cmdKey(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return cmdKeyShow(stdout)
	}
	switch args[0] {
	case "show":
		return cmdKeyShow(stdout)
	case "rotate":
		return cmdKeyRotate(ctx, args[1:], stdout, stderr)
	case "send":
		return cmdKeySend(ctx, args[1:], stdout, stderr)
	case "receive":
		return cmdKeyReceive(ctx, args[1:], stdin, stdout, stderr)
	case "export":
		return cmdKeyExport(args[1:], stdout, stderr)
	case "import":
		return cmdKeyImport(args[1:], stdin, stdout, stderr)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, keyUsage)
		return nil
	}
	fmt.Fprint(stderr, keyUsage)
	return fmt.Errorf("unknown key command %q", args[0])
}

// cmdInit sets up this machine. Later milestones add joining a leaderboard
// and installing the background service.
func cmdInit(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	from := fs.String("import", "", "use an existing identity or Ed25519 key from `file` (- for stdin) instead of creating one")
	passFile := fs.String("passphrase-file", "", "read the import passphrase from the first line of `file`")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path, err := paths.Identity()
	if err != nil {
		return err
	}
	if id, err := keystore.Load(path); err == nil {
		fmt.Fprintf(stdout, "This machine already has an identity.\n\n")
		printIdentity(stdout, id, path)
		return nil
	} else if !errors.Is(err, keystore.ErrNoIdentity) {
		return err
	}

	var id *keystore.Identity
	if *from != "" {
		if id, err = readImport(*from, *passFile, stdin, stderr); err != nil {
			return err
		}
	} else if id, err = keystore.Generate(now()); err != nil {
		return err
	}
	if err := keystore.Save(path, id); err != nil {
		return err
	}
	if *from != "" {
		fmt.Fprintf(stdout, "Imported your identity.\n\n")
	} else {
		fmt.Fprintf(stdout, "Created your identity.\n\n")
	}
	printIdentity(stdout, id, path)
	fmt.Fprintln(stdout, `
There is no recovery if this key is lost. Back it up now, for example:
  trc key export -o trc-identity.pem
and store the file in your password manager.`)
	return nil
}

func loadIdentity() (*keystore.Identity, string, error) {
	path, err := paths.Identity()
	if err != nil {
		return nil, "", err
	}
	id, err := keystore.Load(path)
	return id, path, err
}

func cmdKeyShow(stdout io.Writer) error {
	id, path, err := loadIdentity()
	if err != nil {
		return err
	}
	printIdentity(stdout, id, path)
	return nil
}

func printIdentity(w io.Writer, id *keystore.Identity, path string) {
	t := now()
	cur := id.Chain.Current()
	fmt.Fprintf(w, "Identity:  %s\n", id.ID())
	fmt.Fprintf(w, "Key:       %s (Ed25519", id.KeyID())
	if n := len(id.Chain) - 1; n > 0 {
		fmt.Fprintf(w, ", rotated %s", plural(n, "time"))
	}
	fmt.Fprintln(w, ")")
	fmt.Fprintf(w, "Created:   %s (%s ago)\n", cur.CreateTime.Local().Format("2006-01-02 15:04 MST"), humanAge(id.KeyAge(t)))
	fmt.Fprintf(w, "Stored in: %s\n", path)
	if warn := rotationWarning(id, t); warn != "" {
		fmt.Fprintf(w, "\n%s\n", warn)
	}
}

func rotationWarning(id *keystore.Identity, t time.Time) string {
	if id.KeyAge(t) < keystore.RotationReminder {
		return ""
	}
	return fmt.Sprintf("Your key is %s old. Consider rotating it: trc key rotate", humanAge(id.KeyAge(t)))
}

func cmdKeyRotate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc key rotate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	id, path, err := loadIdentity()
	if err != nil {
		return err
	}
	next, err := id.Rotate(now())
	if err != nil {
		return err
	}
	if err := keystore.Save(path, next); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Rotated your key. Your identity is unchanged.\n\n")
	printIdentity(stdout, next, path)
	announceRotation(ctx, next, stdout, stderr)
	fmt.Fprintln(stdout, `
Your old key stops working on each board once it sees the rotation. Your other
machines and backups still have the old key: move the new one there with
"trc key send", or export it again and import it there.`)
	return nil
}

func cmdKeyExport(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc key export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("o", "", "write to `file` instead of stdout; an existing file is never overwritten")
	passFile := fs.String("passphrase-file", "", "read the passphrase from the first line of `file`")
	if err := fs.Parse(args); err != nil {
		return err
	}
	id, _, err := loadIdentity()
	if err != nil {
		return err
	}
	var pass string
	if *passFile != "" {
		if pass, err = readPassphraseFile(*passFile); err != nil {
			return err
		}
	} else {
		if pass, err = tty.ReadSecret(stderr, fmt.Sprintf("New passphrase (at least %d characters)", keystore.MinPassphrase)); err != nil {
			return err
		}
		again, err := tty.ReadSecret(stderr, "Repeat passphrase")
		if err != nil {
			return err
		}
		if again != pass {
			return errors.New("passphrases don't match")
		}
	}
	b, err := keystore.Export(id, pass)
	if err != nil {
		return err
	}
	if *out == "" {
		_, err = stdout.Write(b)
		return err
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "Wrote %s. Import it on another machine with: trc key import %s\n", *out, *out)
	return nil
}

func cmdKeyImport(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc key import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	replace := fs.Bool("replace", false, "replace this machine's identity with a different one (the current one is lost unless exported)")
	passFile := fs.String("passphrase-file", "", "read the passphrase from the first line of `file`")
	fs.Usage = func() {
		fmt.Fprintln(stderr, `usage: trc key import [flags] [file]   (reads stdin if no file or "-")

Accepts a "trc key export" file, or an Ed25519 private key in PKCS #8 or
OpenSSH format. From 1Password:
  op read "op://Private/trc/private key" | trc key import`)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		fs.Usage()
		return errors.New("too many arguments")
	}
	src := cmp.Or(fs.Arg(0), "-")
	path, err := paths.Identity()
	if err != nil {
		return err
	}
	cur, err := keystore.Load(path)
	if err != nil && !errors.Is(err, keystore.ErrNoIdentity) {
		return err
	}
	id, err := readImport(src, *passFile, stdin, stderr)
	if err != nil {
		return err
	}
	if cur != nil {
		switch {
		case cur.ID() != id.ID() && !*replace:
			return fmt.Errorf("this machine already has identity %s, and the import is %s; "+
				"pass --replace to switch (export the current one first, or it's lost)", cur.ID(), id.ID())
		case cur.ID() == id.ID() && cur.Key.Equal(id.Key):
			fmt.Fprintln(stdout, "This machine already has that key. Nothing changed.")
			return nil
		case cur.ID() == id.ID() && isPrefix(id, cur):
			return errors.New("the import is an older key of your identity; this machine already has a newer one")
		}
	}
	if err := keystore.Save(path, id); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Imported your identity.\n\n")
	printIdentity(stdout, id, path)
	return nil
}

// isPrefix reports whether a's keys are an earlier part of b's chain.
func isPrefix(a, b *keystore.Identity) bool {
	if len(a.Chain) >= len(b.Chain) {
		return false
	}
	for i, l := range a.Chain {
		if !l.PublicKey.Equal(b.Chain[i].PublicKey) {
			return false
		}
	}
	return true
}

func readImport(src, passFile string, stdin io.Reader, stderr io.Writer) (*keystore.Identity, error) {
	var data []byte
	var err error
	if src == "-" {
		if tty.IsTerminal(stdin) {
			fmt.Fprintln(stderr, "Paste the key, then press Ctrl-D (Ctrl-Z then Enter on Windows):")
		}
		data, err = io.ReadAll(io.LimitReader(stdin, 1<<20))
	} else {
		data, err = os.ReadFile(src)
	}
	if err != nil {
		return nil, err
	}
	ask := func(prompt string) (string, error) {
		if passFile != "" {
			return readPassphraseFile(passFile)
		}
		return tty.ReadSecret(stderr, prompt)
	}
	return keystore.Parse(data, ask, now())
}

func readPassphraseFile(name string) (string, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSuffix(line, "\r"), nil
}

func humanAge(d time.Duration) string {
	switch days := int(d.Hours() / 24); {
	case d < time.Minute:
		return "less than a minute"
	case d < time.Hour:
		return plural(int(d.Minutes()), "minute")
	case days < 1:
		return plural(int(d.Hours()), "hour")
	case days < 60:
		return plural(days, "day")
	case days < 730:
		return plural(days/30, "month")
	default:
		return plural(days/365, "year")
	}
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}
