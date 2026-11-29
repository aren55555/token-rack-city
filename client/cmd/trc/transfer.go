// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/aren55555/token-rack-city/client/internal/board"
	"github.com/aren55555/token-rack-city/client/internal/keystore"
	"github.com/aren55555/token-rack-city/client/internal/paths"
	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/protocol/transfer"
)

// announceRotation sends a new key chain to every board. A board that
// can't be reached gets it on the next push.
func announceRotation(ctx context.Context, id *keystore.Identity, stdout, stderr io.Writer) {
	cfg, cfgPath, err := loadConfig()
	if err != nil || len(cfg.Boards) == 0 {
		return
	}
	for i := range cfg.Boards {
		b := &cfg.Boards[i]
		c, err := dialBoard(b, id)
		if err == nil {
			err = syncRotation(ctx, c, b, id)
			c.Close()
		}
		if err != nil {
			fmt.Fprintf(stderr, "warning: %v; it will get the new key on the next push\n", err)
			continue
		}
		fmt.Fprintf(stdout, "%s now uses the new key.\n", b.Name)
	}
	if err := cfg.Save(cfgPath); err != nil {
		fmt.Fprintln(stderr, "warning:", err)
	}
}

// pollInterval is how often "trc key receive" checks the transfer.
var pollInterval = 2 * time.Second

func cmdKeyReceive(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc key receive", flag.ContinueOnError)
	fs.SetOutput(stderr)
	replace := fs.Bool("replace", false, "replace this machine's identity if it has a different one")
	backfill := fs.Bool("backfill", false, "also report this machine's earlier usage (see \"trc join -h\")")
	fs.Usage = func() {
		fmt.Fprintln(stderr, `usage: trc key receive [flags] <board-url>

Receives your identity from another machine through a board you've joined
there. Run "trc key send <code>" on that machine with the code this shows.
The board only relays ciphertext.`)
		fs.PrintDefaults()
	}
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("expected the board's URL")
	}
	base, _, err := board.ParseURL(fs.Arg(0))
	if err != nil {
		return err
	}
	idPath, err := paths.Identity()
	if err != nil {
		return err
	}
	cur, err := keystore.Load(idPath)
	if err != nil && !errors.Is(err, keystore.ErrNoIdentity) {
		return err
	}
	if cur != nil && !*replace {
		return fmt.Errorf("this machine already has identity %s; pass --replace to receive a different one", cur.ID())
	}

	doc, err := board.Discover(ctx, base)
	if err != nil {
		return err
	}
	c, err := board.Dial(doc.GRPCTarget, doc.TLS, nil)
	if err != nil {
		return err
	}
	defer c.Close()
	recv, err := transfer.NewReceiver()
	if err != nil {
		return err
	}
	kt, err := c.KeyTransfer.CreateKeyTransfer(ctx, &trcv1.CreateKeyTransferRequest{
		KeyTransfer: &trcv1.KeyTransfer{ReceiverPublicKey: recv.PublicKey().Bytes()},
	})
	if err != nil {
		return rpcError(board.Name(base), err)
	}
	code, err := transfer.Code(kt.GetName(), recv.PublicKey())
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "On a machine that has your identity, run:\n\n  trc key send %s\n\nWaiting (the code expires at %s)...\n",
		code, kt.GetExpireTime().AsTime().Local().Format("15:04"))

	deadline := kt.GetExpireTime().AsTime()
	for {
		got, err := c.KeyTransfer.GetKeyTransfer(ctx, &trcv1.GetKeyTransferRequest{Name: kt.GetName()})
		if err != nil {
			return rpcError(board.Name(base), err)
		}
		if len(got.GetSealedIdentity()) > 0 {
			plain, err := transfer.Open(kt.GetName(), recv, got.GetSenderPublicKey(), got.GetSealedIdentity())
			if err != nil {
				return err
			}
			id, err := keystore.Parse(plain, func(string) (string, error) {
				return "", errors.New("the transfer held an encrypted identity")
			}, now())
			if err != nil {
				return err
			}
			l, err := lockState(ctx, stderr)
			if err != nil {
				return err
			}
			defer l.Unlock()
			if err := keystore.Save(idPath, id); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Received your identity.\n\n")
			printIdentity(stdout, id, idPath)
			fmt.Fprintln(stdout)
			if _, err := joinBoard(ctx, base, "", "", *backfill, id, stdin, stdout, stderr); err != nil {
				return err
			}
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("the code expired; run \"trc key receive\" again")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func cmdKeySend(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trc key send", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("board", "", "the board to relay through (needed if you're on several)")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: trc key send <code from \"trc key receive\">")
	}
	tname, hash, err := transfer.ParseCode(fs.Arg(0))
	if err != nil {
		return err
	}
	id, _, err := loadIdentity()
	if err != nil {
		return err
	}
	c, b, closeFn, err := connectBoard(ctx, *name)
	if err != nil {
		return err
	}
	defer closeFn()
	kt, err := c.KeyTransfer.GetKeyTransfer(ctx, &trcv1.GetKeyTransferRequest{Name: tname})
	if err != nil {
		return rpcError(b.Name, err)
	}
	plain, err := id.Encode()
	if err != nil {
		return err
	}
	senderPub, sealed, err := transfer.Seal(tname, hash, kt.GetReceiverPublicKey(), plain)
	if err != nil {
		return err
	}
	if _, err := c.KeyTransfer.SealKeyTransfer(ctx, &trcv1.SealKeyTransferRequest{
		Name: tname, SenderPublicKey: senderPub, SealedIdentity: sealed,
	}); err != nil {
		return rpcError(b.Name, err)
	}
	fmt.Fprintf(stdout, "Sent identity %s. The receiving machine should finish in a few seconds.\n", id.ID())
	return nil
}
