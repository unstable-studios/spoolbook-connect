package bridgekit

import (
	"context"
	"strings"
	"testing"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

func TestLinks(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	l := NewLinks(NewMemKV(), "Materials spool")

	bad := []Link{
		{OutsideSpool: 0, Spool: linkTo("s1")},
		{OutsideSpool: 1, Spool: spoolbook.Spool{Brand: "v", Filament: "a/b", Spool: "s"}},
		{OutsideSpool: 1, Spool: spoolbook.Spool{Brand: "", Filament: "f", Spool: "s"}},
	}
	for _, link := range bad {
		if err := l.Put(ctx, link); err == nil {
			t.Errorf("Put(%+v) accepted", link)
		}
	}

	_ = l.Put(ctx, Link{OutsideSpool: 12, Spool: linkTo("a")})
	_ = l.Put(ctx, Link{OutsideSpool: 3, Spool: linkTo("b")})

	all, _ := l.List(ctx)
	if len(all) != 2 {
		t.Fatalf("List = %+v", all)
	}

	if err := l.Delete(ctx, 3); err != nil {
		t.Fatal(err)
	}

	if _, err := l.Get(ctx, 3); err != ErrNotFound {
		t.Errorf("Get after Delete: %v", err)
	}

	if _, err := l.ParseID("12"); err != nil {
		t.Error(err)
	}

	for _, s := range []string{"", "0", "-2", "x"} {
		if _, err := l.ParseID(s); err == nil {
			t.Errorf("ParseID(%q) accepted", s)
		}
	}
}

func TestNotedRereadsTheLink(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	l := NewLinks(NewMemKV(), "Materials spool")
	_ = l.Put(ctx, Link{OutsideSpool: 1, Spool: linkTo("s1")})
	_ = l.Put(ctx, Link{OutsideSpool: 2, Spool: linkTo("s2")})

	// relinked to another spoolbook spool meanwhile: the new link stays fresh
	_ = l.Put(ctx, Link{OutsideSpool: 1, Spool: linkTo("other")})
	if err := l.Noted(ctx, 1, linkTo("s1"), 500); err != nil {
		t.Fatal(err)
	}

	if got, _ := l.Get(ctx, 1); got.Spool != linkTo("other") || got.Remaining != nil {
		t.Errorf("link = %+v", got)
	}

	// unlinked meanwhile: not written back
	_ = l.Delete(ctx, 2)
	if err := l.Noted(ctx, 2, linkTo("s2"), 500); err != nil {
		t.Fatal(err)
	}

	if _, err := l.Get(ctx, 2); err != ErrNotFound {
		t.Errorf("an unlinked spool came back: %v", err)
	}

	if err := l.Noted(ctx, 1, linkTo("other"), 400); err != nil {
		t.Fatal(err)
	}

	if got, _ := l.Get(ctx, 1); got.Remaining == nil || *got.Remaining != 400 {
		t.Errorf("link = %+v", got)
	}
}

func TestLinkErrorsNameTheBridgesSpool(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	l := NewLinks(NewMemKV(), "Spoolman spool")

	err := l.Put(ctx, Link{OutsideSpool: 0, Spool: linkTo("s1")})
	if err == nil || !strings.Contains(err.Error(), "Spoolman spool") || strings.Contains(err.Error(), "Materials") {
		t.Errorf("Put error = %v", err)
	}

	if _, err := l.ParseID("x"); err == nil || !strings.Contains(err.Error(), "Spoolman spool") {
		t.Errorf("ParseID error = %v", err)
	}
}
