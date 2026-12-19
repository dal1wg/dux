package minion

import (
	"context"
	"io"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"

	minionv1 "dux/internal/proto/minion/v1"
)

type fakeClientStream struct {
	grpc.ClientStream
	ctx    context.Context
	recvCh chan *minionv1.MasterFrame
	sentCh chan *minionv1.AgentFrame
}

func (f *fakeClientStream) Send(frame *minionv1.AgentFrame) error {
	select {
	case f.sentCh <- frame:
		return nil
	case <-f.ctx.Done():
		return f.ctx.Err()
	}
}

func (f *fakeClientStream) Recv() (*minionv1.MasterFrame, error) {
	select {
	case frame, ok := <-f.recvCh:
		if !ok {
			return nil, io.EOF
		}
		return frame, nil
	case <-f.ctx.Done():
		return nil, f.ctx.Err()
	}
}

func (f *fakeClientStream) CloseSend() error { return nil }

func (f *fakeClientStream) Context() context.Context { return f.ctx }

// TestServeResendsUncommittedPendingResultOnReconnect verifies the minion
// replays a journaled result with the same result_id when a Hello receipt is
// answered NOT_COMMITTED (e.g. after a dispatch stream was closed mid-batch),
// and clears the journal only after a committed acknowledgement.
func TestServeResendsUncommittedPendingResultOnReconnect(t *testing.T) {
	journal, err := OpenJournal(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	defer func() { _ = journal.Close() }()
	exec := NewExecutor(journal)
	exec.Register("discover", ActionClassRead, func(ctx context.Context, d Dispatch) (string, []byte, string, error) {
		return OutcomeSucceeded, []byte(`{"ok":true}`), "", nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, dup, err := exec.Handle(ctx, Dispatch{JobID: "job-1", Attempt: 1, Action: "discover", ParamsDigest: "digest-1"})
	if err != nil || dup || first.ResultID == "" {
		t.Fatalf("seed pending result = %+v dup=%v err=%v", first, dup, err)
	}

	stream := &fakeClientStream{
		ctx: ctx, recvCh: make(chan *minionv1.MasterFrame, 4), sentCh: make(chan *minionv1.AgentFrame, 4),
	}
	sess := &Session{
		hostID:            "host-1",
		stream:            stream,
		Welcome:           &minionv1.Welcome{Approved: true, SessionEpoch: 1},
		HeartbeatInterval: time.Hour,
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- sess.Serve(ctx, exec) }()

	// Reconnect handshake receipt is answered NOT_COMMITTED: the minion must
	// resend the original Result frame unchanged.
	stream.recvCh <- &minionv1.MasterFrame{Frame: &minionv1.MasterFrame_ResultAck{
		ResultAck: &minionv1.ResultAck{ResultId: first.ResultID, ConflictCode: "NOT_COMMITTED"},
	}}
	select {
	case frame := <-stream.sentCh:
		res := frame.GetResult()
		if res == nil || res.JobId != "job-1" || res.ResultId != first.ResultID || res.ParamsDigest != "digest-1" ||
			res.Outcome != minionv1.JobOutcome_JOB_OUTCOME_SUCCEEDED || string(res.ResultPayload) != `{"ok":true}` {
			t.Fatalf("resent result frame = %#v", frame)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("minion did not resend pending result after NOT_COMMITTED")
	}
	rec, err := journal.Get(ctx, "job-1")
	if err != nil || rec.Acked {
		t.Fatalf("journal acked before server commit ack: %+v err=%v", rec, err)
	}
	// Committed ack clears the pending journal entry.
	stream.recvCh <- &minionv1.MasterFrame{Frame: &minionv1.MasterFrame_ResultAck{
		ResultAck: &minionv1.ResultAck{ResultId: first.ResultID, Committed: true},
	}}
	deadline := time.Now().Add(3 * time.Second)
	for {
		rec, err = journal.Get(ctx, "job-1")
		if err == nil && rec.Acked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("journal not acked after committed ack: %+v err=%v", rec, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-serveDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("Serve did not stop after cancel")
	}
}
