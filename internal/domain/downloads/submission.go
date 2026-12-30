package downloads

import (
	"context"
	"time"

	"github.com/riverqueue/river/rivertype"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type Submission struct {
	store             *store.Store
	root              string
	target            string
	owner             model.BlackholeOwner
	fence             store.Fence
	attempt           *rivertype.JobRow
	poll              time.Duration
	clock             func() time.Time
	degraded          func(context.Context, *ent.Download) bool
	connection        func(context.Context) (*torrenttransport.Connection, error)
	fetch             func(context.Context, *ent.Download) ([]byte, error)
	content           func(context.Context, *ent.Download, string, []dlclient.File, dlclient.Caps) (string, error)
	send              func(context.Context, *ent.Download, TorrentDownloadClient, []byte) error
	observe           func(context.Context, *ent.Download, TorrentDownloadClient) error
	record            func(context.Context, *ent.Download, nzbfast.Observation, string, time.Duration) error
	recordObservation func(context.Context, *ent.Download, nzbfast.Observation) error
	blockTarget       func(context.Context, *ent.Download) error
}

func NewSubmission(db *store.Store, root, target string, owner model.BlackholeOwner, fence store.Fence, attempt *rivertype.JobRow,
	poll time.Duration, connection func(context.Context) (*torrenttransport.Connection, error),
	fetch func(context.Context, *ent.Download) ([]byte, error),
	content func(context.Context, *ent.Download, string, []dlclient.File, dlclient.Caps) (string, error),
	send func(context.Context, *ent.Download, TorrentDownloadClient, []byte) error,
	observe func(context.Context, *ent.Download, TorrentDownloadClient) error,
	record func(context.Context, *ent.Download, nzbfast.Observation, string, time.Duration) error,
	recordObservation func(context.Context, *ent.Download, nzbfast.Observation) error,
	blockTarget func(context.Context, *ent.Download) error,
	clock func() time.Time, degraded func(context.Context, *ent.Download) bool) *Submission {
	return &Submission{store: db, root: root, target: target, owner: owner, fence: fence, attempt: attempt,
		poll: poll, clock: clock, degraded: degraded, connection: connection, fetch: fetch, content: content, send: send, observe: observe,
		record: record, recordObservation: recordObservation, blockTarget: blockTarget}
}
