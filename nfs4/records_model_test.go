package nfs4

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ymmt2005/goint/mbt"

	"github.com/fujiwara/nfs4s3/rpc"
)

// recordsState is a state of models/clients.qnt.
type recordsState struct {
	Record      []string `json:"record"`
	Confirmed   []string `json:"confirmed"`
	Complete    []string `json:"complete"`
	Reclaimed   []string `json:"reclaimed"`
	Holder      string   `json:"holder"`
	Grace       bool     `json:"grace"`
	Reclaimable []string `json:"reclaimable"`
	Forgetting  []string `json:"forgetting"`
	recordsOfTheModel
}

// recordsOfTheModel is what the server does not have: what the clients
// believe, and the counts that keep the model small.
type recordsOfTheModel struct {
	Claim    map[string]string `json:"claim"`
	Passed   map[string]bool   `json:"passed"`
	Crashes  int               `json:"crashes"`
	Expiries int               `json:"expiries"`
}

// recordsRun is a server with the clients of one run of the model. The lock
// of the model is an open of one file that denies every other open.
type recordsRun struct {
	t       *testing.T
	stores  *testStores
	clock   *fakeClock
	s       *testServer
	clients map[string]*testClient
	fh      []byte
	open    map[string]stateid
}

var lockOfTheModel = openArgs{access: shareAccessBoth, deny: shareDenyBoth}

func (r *recordsRun) start() {
	r.s = startTestServer(r.t, r.stores.open(r.t), Config{Now: r.clock.Now, LeaseTime: time.Hour, noLeaseCheck: true})
	r.clients = make(map[string]*testClient)
}

// take makes a step of the model happen in the server.
func (r *recordsRun) take(step mbt.Step) error {
	var with struct {
		C string `json:"c,omitzero"`
	}
	if err := step.With(&with); err != nil {
		return err
	}
	c, st := r.clients[with.C], r.s.srv.state
	switch step.Action {
	case "connect":
		cred := map[string]rpc.Cred{"a": alice, "b": bob}[with.C]
		c = r.s.dial(r.t, cred)
		c.sessionOnly(with.C, verifier{1})
		r.clients[with.C] = c
	case "finish":
		c.ok(reclaimComplete())
	case "lock":
		var res openResult
		a := lockOfTheModel
		a.create, a.createMode, a.name, a.attrs = true, createUnchecked, "f", modeAttr(0o666)
		var fh []byte
		got := c.run(putrootfh(), open(a, &res), getfh(&fh))
		if len(step.Refused) > 0 {
			if got.status == OK {
				return fmt.Errorf("the server gave the lock to %s", with.C)
			}
			return nil
		}
		if got.status != OK {
			return fmt.Errorf("the server refused the lock to %s with status %d", with.C, got.status)
		}
		r.fh, r.open[with.C] = fh, res.stateid
	case "unlock":
		c.ok(putfh(r.fh), closeOp(r.open[with.C]))
	case "reclaim":
		var want bool
		if err := step.Answer(&want); err != nil {
			return err
		}
		var res openResult
		a := lockOfTheModel
		a.claim = claimPrevious
		got := c.run(putfh(r.fh), open(a, &res))
		if (got.status == OK) != want {
			return fmt.Errorf("the reclaim of %s: status %d, and the model grants it: %v", with.C, got.status, want)
		}
		r.open[with.C] = res.stateid
	case "expire":
		// As when the lease has run out, up to where the server gives
		// up the lock of its state: the records come after that.
		st.mu.Lock()
		st.removeClient(st.confirmed[with.C])
		st.mu.Unlock()
		delete(r.clients, with.C)
	case "forget":
		r.s.srv.syncRecord(context.Background(), with.C)
	case "graceEnd":
		st.mu.Lock()
		st.endGrace()
		st.mu.Unlock()
	case "crash":
		r.start()
	default:
		return fmt.Errorf("an action that the test does not know: %s", step.Action)
	}
	return nil
}

// same compares the server with a state of the model.
func (r *recordsRun) same(want recordsState) error {
	got := recordsState{Record: clientRecords(r.t, r.s)}
	st := r.s.srv.state
	st.mu.Lock()
	for owner, c := range st.confirmed {
		got.Confirmed = append(got.Confirmed, owner)
		if c.reclaimComplete {
			got.Complete = append(got.Complete, owner)
		}
		if c.reclaimed {
			got.Reclaimed = append(got.Reclaimed, owner)
		}
	}
	for _, o := range st.opens {
		if got.Holder != "" {
			got.Holder += " and "
		}
		got.Holder += o.client.owner
	}
	got.Grace = st.grace
	for owner := range st.reclaimable {
		got.Reclaimable = append(got.Reclaimable, owner)
	}
	for owner := range st.forgetting {
		got.Forgetting = append(got.Forgetting, owner)
	}
	st.mu.Unlock()
	for _, f := range []struct {
		name      string
		got, want []string
	}{
		{"record", got.Record, want.Record},
		{"confirmed", got.Confirmed, want.Confirmed},
		{"complete", got.Complete, want.Complete},
		{"reclaimed", got.Reclaimed, want.Reclaimed},
		{"reclaimable", got.Reclaimable, want.Reclaimable},
		{"forgetting", got.Forgetting, want.Forgetting},
	} {
		slices.Sort(f.got)
		slices.Sort(f.want)
		if !slices.Equal(f.got, f.want) {
			return fmt.Errorf("%s: %q, want %q", f.name, f.got, f.want)
		}
	}
	if got.Holder != want.Holder {
		return fmt.Errorf("holder: %q, want %q", got.Holder, want.Holder)
	}
	if got.Grace != want.Grace {
		return fmt.Errorf("grace: %v, want %v", got.Grace, want.Grace)
	}
	return nil
}

// TestRecordsFollowTheModel makes the server take the runs that goint chooses
// from models/clients.qnt, and compares it with the model after every step:
// the records in the store, the clients and what they said, who has the
// file, the grace period, and the records that are to be deleted.
func TestRecordsFollowTheModel(t *testing.T) {
	histories := mbt.Histories[recordsState](t, mbt.Spec{File: "../models/clients.qnt", Module: "clients_base"})
	for i, h := range histories {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			r := &recordsRun{t: t, stores: newTestStores(t), clock: newFakeClock(), open: make(map[string]stateid)}
			r.start()
			h.Replay(t, func(n int) error { return r.take(h.Steps[n]) }, r.same)
		})
	}
}
