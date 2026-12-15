package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
	"github.com/Avalanche-io/c4-operator/internal/provenance/people"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
	"github.com/Avalanche-io/c4-operator/internal/termtext"
)

// runBookRefusals lists the refusals the farm book signed that the store
// contradicts today (farmbook.CheckRefusals): refused as missing while the
// store holds the entry, or as record-missing while it holds the record.
// Before a read that failed refused nothing, one failed read could sign
// either; each line names whose act to ask for again. It writes nothing:
// it reads the CA's certificate (never its key), the system store with
// the manager's credentials, and the book's head.
func runBookRefusals(args []string) error {
	fs := flag.NewFlagSet("book-refusals", flag.ContinueOnError)
	signingNS := fs.String("signing-namespace", "c4-signing", "namespace of the farm's signing CA, the system store's credentials and the book's head")
	store := fs.String("system-store", "", "the installation's system store, shards as [name=]url,... as the manager's --system-store names it (required)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: c4-operator book-refusals --system-store SHARDS [--signing-namespace NS]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if *store == "" {
		return errors.New("--system-store is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	cfg := ctrl.GetConfigOrDie()
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	sec, err := kube.CoreV1().Secrets(*signingNS).Get(ctx, caSecret, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("the signing CA's certificate: %w", err)
	}
	crt := sec.Data["tls.crt"]
	roots, err := provenance.RootsFromPEM(crt)
	if err != nil {
		return err
	}
	blk, _ := pem.Decode(crt)
	if blk == nil {
		return errors.New("the signing CA's certificate is not PEM")
	}
	ca, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return err
	}
	farm := provenance.FarmID(ca)
	creds, err := storeCredentials(ctx, kube, *signingNS, systemStoreSecret)
	if err != nil {
		return err
	}
	var specs []storeurl.Spec
	for _, sh := range splitList(*store) {
		specs = append(specs, storeurl.ParseSpec(sh))
	}
	sharded, err := storeurl.OpenSharded(specs, creds)
	if err != nil {
		return fmt.Errorf("--system-store: %w", err)
	}
	st := shardStore{sharded}
	c, err := client.New(cfg, client.Options{Scheme: newScheme()})
	if err != nil {
		return err
	}
	b, _, err := (&farmbook.Reader{Farm: farm, Roots: roots, Store: st, Pointer: &farmbook.SecretPointer{Client: c, Namespace: *signingNS}}).Sync(ctx)
	if err != nil {
		return fmt.Errorf("the farm book: %w", err)
	}
	rep, err := farmbook.CheckRefusals(ctx, b, st)
	if err != nil {
		return err
	}
	fmt.Print(refusalReport(farm, roots, rep))
	return nil
}

// refusalReport is a line for each wrongful refusal (its reason, segment,
// submission, act, and whom it names, proven or not by the record or
// signature it carries) and a last line counting what was found, what
// stands, and what could not be judged, so a report with no wrongful
// refusal says "none found", never "none".
func refusalReport(farm string, roots *x509.CertPool, rep *farmbook.RefusalReport) string {
	var b strings.Builder
	for _, w := range rep.Wrongful {
		names, proven := people.RefusedBy(farm, roots, farmbook.PageEntry{ID: w.Submission, Entry: w.Entry, Record: w.Record})
		// Everything taken from the entry is whatever its writer wrote
		// (a forger's, unless proven): printed only as text a terminal
		// doesn't act on.
		for i, n := range names {
			names[i] = termtext.Printable(n)
		}
		who := "names " + strings.Join(names, ", ")
		if len(names) == 0 {
			who = "names no one"
		}
		if proven {
			who += " (proven)"
		} else {
			who += " (not proven)"
		}
		fmt.Fprintf(&b, "wrongful  %s  segment %d  %s  %s  %s\n", w.Reason, w.Segment, w.Submission, refusedAct(w.Entry), who)
	}
	fmt.Fprintf(&b, "%d wrongful (the store holds the object now: ask for each act again), %d standing (the object is still absent), %d not judged (refused as rejected, or the entry is gone)", len(rep.Wrongful), rep.Rightful, rep.Unjudged)
	if len(rep.Wrongful) == 0 {
		b.WriteString("; none found, which is not the same as none")
	}
	b.WriteString("\n")
	return b.String()
}

// refusedAct names a refused entry's act: a control entry's act and what
// it was on, or a people's entry's kind.
func refusedAct(raw []byte) string {
	var e farmbook.Entry
	if err := json.Unmarshal(raw, &e); err != nil || e.Kind == "" {
		return "an entry that does not read"
	}
	if e.Kind == farmbook.KindControl && e.Act != "" {
		return termtext.Printable(e.Act) + " on " + termtext.Printable(e.Subject)
	}
	return termtext.Printable(e.Kind) + " entry"
}
