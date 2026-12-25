// Package worker adalah worker antrean tunggal AwanPlod: memompa file
// video dari link berbagi Google Drive (anyone-with-link, endpoint
// publik usercontent) ke sesi resumable YouTube per chunk tanpa
// menyimpan file utuh di disk maupun memori (satu buffer chunk,
// bawaan 8 MiB), lalu memasang thumbnail dan menyinkronkan jadwal.
//
// Janji yang dijaga di sini:
//   - privacy selalu private + publishAt tugas, notifySubscribers=false;
//   - jadwal <30 menit saat sesi dimulai ditahan perlu_perhatian,
//     tidak diupload dan tidak tayang langsung; chunk final juga
//     dicek tepat sebelum PUT terhadap publishAt terikat sesi
//     (margin 5 menit) agar sesi lama tidak selesai sesudah jadwal
//     terikatnya lewat/mepet dan menayangkan video langsung;
//   - sesi upload URI + offset persisten (URI terenkripsi) sehingga
//     restart/putus melanjutkan dari byte yang diakui Google;
//   - token hanya lewat jalur refresh internal/googleauth;
//   - token/secret/URI sesi tidak masuk log maupun pesan error;
//   - satu worker FIFO in-process, reconcile tugas proses saat boot.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // zona Pacific untuk reset kuota, binary ramping tanpa tzdata sistem

	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/googleauth"
	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
)

const (
	// DefaultChunkSize adalah ukuran chunk streaming: 8 MiB, kelipatan
	// 256 KB seperti disyaratkan sesi resumable YouTube. Buffer worker
	// hanya satu chunk ini.
	DefaultChunkSize = 8 << 20
	// minPublishLead adalah jarak minimal jadwal tayang saat sesi
	// upload dimulai; lebih mepet dari ini tugas ditahan.
	minPublishLead = 30 * time.Minute
	// scheduleSyncLead adalah jarak minimal jadwal baru agar aman
	// disinkronkan ke video yang sudah terupload.
	scheduleSyncLead = 30 * time.Minute
	// finalChunkMargin adalah margin aman sebelum publishAt yang
	// terikat di sesi (SyncedPublishAt) untuk mengirim chunk final —
	// satu-satunya PUT yang menciptakan video. Keputusan: 5 menit.
	// Cukup untuk PUT final 8 MiB di uplink lambat (±256 kbps ≈
	// 4,4 menit) plus sinkron jadwal/thumbnail sesudahnya, dan sama
	// dengan ambang buang-sesi-lama saat resume dimulai. Tugas normal
	// yang terjadwal jauh (lead buat/ulangi 60 menit) dan selesai
	// upload >5 menit sebelum tayang tidak terganggu; yang selesai
	// mepet di dalam margin ditahan/dimulai ulang sesinya daripada
	// tayang langsung sebelum sinkron/thumbnail siap. Margin ini
	// mengurangi, bukan menghapus, risiko PUT final yang berjalan
	// lebih lama dari margin (lihat known-issues).
	finalChunkMargin = 5 * time.Minute
	// maxRetryAfterDelay membatasi petunjuk Retry-After Google yang
	// dihormati saat tugas kembali antre: lebih lama dari ini worker
	// mencoba lagi sesudah 1 jam dan menerima petunjuk baru bila
	// Google masih membatasi, daripada memarkir tugas tanpa batas.
	maxRetryAfterDelay = time.Hour
	// maxChunkRetrySleep membatasi tidur di dalam pumpChunks (worker
	// tunggal: tidur lama memblokir tugas lain). Retry-After lebih
	// lama dari ini membuat tugas kembali antre dengan
	// next_attempt_at, bukan tidur di tempat.
	maxChunkRetrySleep = 30 * time.Second
	// maxThumbnailBytes adalah batas thumbnail YouTube (2 MB).
	maxThumbnailBytes = 2 << 20
	// maxSessionRestarts membatasi mulai-ulang sesi kedaluwarsa dalam
	// satu kali pemrosesan agar tidak berputar selamanya.
	maxSessionRestarts = 2
)

// Options adalah opsi Worker; nilai nol berarti bawaan produksi.
// ChunkSize/Now/Sleep/Backoff bisa diinjeksi tes.
type Options struct {
	ChunkSize    int64
	MaxAttempts  int
	PollInterval time.Duration
	Now          func() time.Time
	Sleep        func(ctx context.Context, d time.Duration) error
	Backoff      func(attempt int) time.Duration
	Logger       *log.Logger
	// RequestTimeout membatasi satu panggilan Google (termasuk satu
	// chunk 8 MiB di uplink lambat).
	RequestTimeout time.Duration
	// TokenMaxAge: access token di-refresh proaktif sesudah umur ini
	// (token Google berlaku ±1 jam; upload 1 GB+ bisa lebih lama).
	TokenMaxAge time.Duration
	// MaxChunkFailures adalah kegagalan beruntun tanpa kemajuan yang
	// ditoleransi di dalam satu pemrosesan sebelum tugas kembali
	// antre dengan backoff.
	MaxChunkFailures int
}

// Worker memproses antrean tugas satu per satu.
type Worker struct {
	store  *store.Store
	box    *secretbox.Box
	google *googleapi.Client
	tokens *googleauth.Refresher
	opts   Options
	// mu memastikan hanya satu pemrosesan berjalan dalam proses ini,
	// walau Run dan pemanggil manual balapan.
	mu sync.Mutex
}

// New membuat Worker. google boleh nil (URL bawaan Google); pemanggil
// produksi sebaiknya memberi klien dengan transport ber-timeout
// dial/header tetapi tanpa timeout total, agar chunk besar di uplink
// lambat tidak dibunuh di tengah.
func New(st *store.Store, secret []byte, google *googleapi.Client, opts Options) *Worker {
	if opts.ChunkSize <= 0 {
		opts.ChunkSize = DefaultChunkSize
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 5
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 2 * time.Second
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = sleepContext
	}
	if opts.Backoff == nil {
		opts.Backoff = defaultBackoff
	}
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = 10 * time.Minute
	}
	if opts.TokenMaxAge <= 0 {
		opts.TokenMaxAge = 45 * time.Minute
	}
	if opts.MaxChunkFailures <= 0 {
		opts.MaxChunkFailures = 4
	}
	box := secretbox.New(secret)
	return &Worker{
		store:  st,
		box:    box,
		google: google,
		tokens: &googleauth.Refresher{Store: st, Box: box, Google: google},
		opts:   opts,
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// defaultBackoff: 30 detik, 1, 2, 4, ... menit, maks 15 menit.
func defaultBackoff(attempt int) time.Duration {
	d := 30 * time.Second
	for i := 1; i < attempt && d < 15*time.Minute; i++ {
		d *= 2
	}
	if d > 15*time.Minute {
		d = 15 * time.Minute
	}
	return d
}

func (w *Worker) now() time.Time { return w.opts.Now() }

// Run menjalankan worker sampai ctx dibatalkan: reconcile tugas yang
// tertinggal di status proses (restart), lalu klaim FIFO terus
// menerus. Satu tugas jalan pada satu waktu.
func (w *Worker) Run(ctx context.Context) {
	if n, err := w.store.ReconcileProcessingTasks(ctx, w.now()); err != nil {
		w.opts.Logger.Printf("worker: reconcile tugas proses gagal: %v", err)
	} else if n > 0 {
		w.opts.Logger.Printf("worker: %d tugas proses dikembalikan ke antrean untuk dilanjutkan", n)
	}
	for {
		processed, err := w.ProcessNext(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			w.opts.Logger.Printf("worker: klaim tugas gagal: %v", err)
		}
		if processed {
			continue
		}
		if err := w.opts.Sleep(ctx, w.opts.PollInterval); err != nil {
			return
		}
	}
}

// ProcessNext mengklaim dan memproses satu tugas antre tertua yang
// sudah waktunya. Mengembalikan false bila antrean kosong/belum
// waktunya. Dipakai Run dan tes.
func (w *Worker) ProcessNext(ctx context.Context) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	task, claimed, err := w.store.ClaimNextTask(ctx, w.now())
	if err != nil || !claimed {
		return claimed, err
	}
	terr := w.process(ctx, task)
	w.applyOutcome(ctx, task, terr)
	return true, nil
}

// --- Hasil pemrosesan ---

type outcomeKind int

const (
	outcomeDone outcomeKind = iota
	// outcomeDoneWarning: tugas selesai, tetapi ada catatan yang
	// harus terlihat (playlist gagal dimasukkan).
	outcomeDoneWarning
	// outcomeNone: status akhir sudah tercatat di tempat lain
	// (mis. video tercatat sesudah pembatalan → perlu_perhatian).
	outcomeNone
	outcomeCancelled
	outcomeAttention
	outcomeFailed
	outcomeRetry
	outcomeShutdown
	// outcomeRestartSession: sesi kedaluwarsa di tengah jalan; ulangi
	// tahap upload dengan sesi baru dalam pemrosesan yang sama.
	outcomeRestartSession
	// outcomeReupload: video tercatat ternyata sudah terhapus di
	// YouTube (404 saat sinkron/thumbnail); catatan video sudah
	// dikosongkan, ulangi dari tahap upload dalam pemrosesan sama.
	outcomeReupload
)

type taskError struct {
	kind outcomeKind
	msg  string
	// retryAfter adalah petunjuk Retry-After Google untuk
	// outcomeRetry (0 = pakai backoff biasa).
	retryAfter time.Duration
	// parkUntil: tugas diparkir sampai waktu ini (reset kuota
	// harian Google), melewati batas MaxAttempts karena menunggu
	// bukan kegagalan beruntun.
	parkUntil time.Time
}

func attentionf(format string, args ...any) *taskError {
	return &taskError{kind: outcomeAttention, msg: fmt.Sprintf(format, args...)}
}

func failedf(format string, args ...any) *taskError {
	return &taskError{kind: outcomeFailed, msg: fmt.Sprintf(format, args...)}
}

func retryf(format string, args ...any) *taskError {
	return &taskError{kind: outcomeRetry, msg: fmt.Sprintf(format, args...)}
}

var errCancelled = &taskError{kind: outcomeCancelled}
var errShutdown = &taskError{kind: outcomeShutdown}
var errNone = &taskError{kind: outcomeNone}

// applyOutcome mencatat status akhir tugas. Transisi store dijaga
// status proses; ErrTaskState berarti pengguna membatalkan di tengah
// jalan dan status dibatalkan tidak boleh ditimpa.
func (w *Worker) applyOutcome(ctx context.Context, task store.Task, terr *taskError) {
	now := w.now()
	// Konteks pemrosesan bisa sudah dibatalkan (shutdown); pencatatan
	// akhir memakai konteks segar berbatas waktu agar tidak hilang.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()

	var err error
	logAction, logMessage := "", ""
	switch {
	case terr == nil || terr.kind == outcomeDoneWarning:
		err = w.store.MarkTaskDone(recordCtx, task.ID, now)
		logAction = "tugas_selesai"
		logMessage = fmt.Sprintf("Upload %q selesai, terjadwal di YouTube.", task.Title)
		if terr != nil && terr.msg != "" {
			logMessage += " " + terr.msg
		}
		w.opts.Logger.Printf("worker: tugas %d selesai, terjadwal di YouTube", task.ID)
	case terr.kind == outcomeNone, terr.kind == outcomeCancelled:
		w.opts.Logger.Printf("worker: tugas %d berhenti (dibatalkan/sudah tercatat)", task.ID)
		return
	case terr.kind == outcomeShutdown:
		// Status proses dibiarkan; reconcile boot berikutnya
		// mengembalikannya ke antrean untuk dilanjutkan dari offset.
		w.opts.Logger.Printf("worker: tugas %d terputus shutdown, dilanjutkan sesudah restart", task.ID)
		return
	case terr.kind == outcomeAttention:
		err = w.store.MarkTaskNeedsAttention(recordCtx, task.ID, terr.msg, now)
		logAction = "tugas_perlu_perhatian"
		logMessage = fmt.Sprintf("Upload %q perlu perhatian: %s", task.Title, terr.msg)
		w.opts.Logger.Printf("worker: tugas %d perlu perhatian: %s", task.ID, terr.msg)
	case terr.kind == outcomeFailed:
		err = w.store.MarkTaskFailed(recordCtx, task.ID, terr.msg, now)
		logAction = "tugas_gagal"
		logMessage = fmt.Sprintf("Upload %q gagal: %s", task.Title, terr.msg)
		w.opts.Logger.Printf("worker: tugas %d gagal: %s", task.ID, terr.msg)
	case terr.kind == outcomeRetry:
		attempts := task.Attempts
		if fresh, ferr := w.store.TaskByID(recordCtx, task.ID); ferr == nil {
			attempts = fresh.Attempts
		}
		if !terr.parkUntil.IsZero() && terr.parkUntil.After(now) {
			err = w.store.RequeueTaskForRetry(recordCtx, task.ID, terr.msg, terr.parkUntil, now)
			logAction = "tugas_parkir_kuota"
			logMessage = fmt.Sprintf("Upload %q diparkir menunggu reset kuota: %s", task.Title, terr.msg)
			w.opts.Logger.Printf("worker: tugas %d parkir kuota sampai %s", task.ID, terr.parkUntil.Format(time.RFC3339))
		} else if attempts >= w.opts.MaxAttempts {
			msg := fmt.Sprintf("%s Sudah dicoba %d kali tanpa kemajuan. Periksa koneksi/Google, lalu ulangi tugas ini manual; upload dilanjutkan dari byte terakhir.", terr.msg, attempts)
			err = w.store.MarkTaskFailed(recordCtx, task.ID, msg, now)
			logAction = "tugas_gagal"
			logMessage = fmt.Sprintf("Upload %q gagal: %s", task.Title, msg)
			w.opts.Logger.Printf("worker: tugas %d gagal sesudah %d percobaan: %s", task.ID, attempts, terr.msg)
		} else {
			delay := w.opts.Backoff(attempts)
			// Hormati Retry-After Google, dibatasi agar tugas tidak
			// terparkir tanpa batas dan tidak memendekkan backoff.
			delay = max(delay, min(terr.retryAfter, maxRetryAfterDelay))
			next := now.Add(delay)
			msg := terr.msg + " Mencoba lagi otomatis."
			err = w.store.RequeueTaskForRetry(recordCtx, task.ID, msg, next, now)
			w.opts.Logger.Printf("worker: tugas %d kembali antre (percobaan %d): %s", task.ID, attempts, terr.msg)
		}
	default:
		err = w.store.MarkTaskFailed(recordCtx, task.ID, "Worker berhenti karena keadaan tak terduga. Ulangi tugas ini.", now)
	}
	if err == nil && logAction != "" {
		if lerr := w.store.LogActivity(recordCtx, store.ActivityEntry{
			UserID: task.OwnerUserID, ActorLabel: "worker",
			Action: logAction, Message: logMessage,
			TaskID: task.ID, ChannelID: task.ChannelID,
		}); lerr != nil {
			w.opts.Logger.Printf("worker: mencatat log aktivitas tugas %d gagal: %v", task.ID, lerr)
		}
	}
	if errors.Is(err, store.ErrTaskState) {
		w.opts.Logger.Printf("worker: tugas %d statusnya berubah di tengah jalan (dibatalkan), hasil worker tidak menimpa", task.ID)
	} else if err != nil {
		w.opts.Logger.Printf("worker: mencatat hasil tugas %d gagal: %v", task.ID, err)
	}
}

// --- Klasifikasi error Google ---

type linkKind int

const (
	linkNone linkKind = iota
	linkChannel
)

var errLinkGone = errors.New("tautan sudah diputuskan")

// classify memetakan error panggilan Google ke hasil tugas:
// invalid_grant/scope menyusut → perlu perhatian + tautan ditandai
// perlu tautkan ulang; kuota habis → perlu perhatian tanpa retry;
// tidak ditemukan/akses ditolak → perlu perhatian; jaringan/5xx/rate
// limit → retry backoff; 4xx lain → gagal pesan manusia.
func (w *Worker) classify(ctx context.Context, task store.Task, link linkKind, err error) *taskError {
	return w.classifyMsg(ctx, task, link, err, "")
}

func (w *Worker) classifyMsg(ctx context.Context, task store.Task, link linkKind, err error, notFoundMsg string) *taskError {
	if ctx.Err() != nil {
		return errShutdown
	}
	if errors.Is(err, store.ErrTaskState) {
		return errCancelled
	}
	if errors.Is(err, errLinkGone) {
		return attentionf("Channel tugas ini sudah diputuskan dari AwanPlod. Tautkan ulang channel yang sama dari halaman Channel; tugas ini tersambung kembali lalu bisa diulangi.")
	}
	code := googleapi.CodeOf(err)
	switch {
	case googleapi.IsInvalidGrant(err), googleapi.IsInsufficientScope(err),
		errors.Is(err, secretbox.ErrDecrypt), errors.Is(err, store.ErrNotFound):
		w.markLinkNeedsRelink(ctx, task, link, err)
		_, message := googleauth.StatusFromError(err)
		return attentionf("%s Sesudah ditautkan ulang, ulangi tugas ini.", message)
	case googleapi.IsLinkInaccessible(err):
		// Link belum anyone-with-link / halaman peringatan: manusia
		// yang harus memperbaiki, bukan retry.
		return attentionf("%s", err.Error())
	case googleapi.CodeOf(err) == googleapi.CodeDownloadQuota:
		// Kuota unduhan Drive (429) bersifat sementara: coba lagi
		// otomatis, menghormati Retry-After bila Google mengirimnya.
		return &taskError{kind: outcomeRetry, msg: err.Error(),
			retryAfter: googleapi.RetryAfterOf(err)}
	case googleapi.IsQuotaExceeded(err):
		until := nextQuotaReset(w.now())
		what := "Kuota API YouTube project Google ini sudah habis"
		if code == "uploadLimitExceeded" {
			what = "Batas upload harian channel ini sudah tercapai"
		}
		return &taskError{kind: outcomeRetry, parkUntil: until,
			msg: fmt.Sprintf("%s. Tugas diparkir dan dicoba lagi otomatis sesudah reset kuota %s.", what, until.Add(7*time.Hour).Format("2 Jan 2006 15:04")+" WIB")}
	case code == "invalid_client", code == "unauthorized_client":
		return attentionf("%s", err.Error())
	case googleapi.IsNotFound(err):
		if notFoundMsg != "" {
			return attentionf("%s", notFoundMsg)
		}
		return attentionf("%s", err.Error())
	case code == "forbidden", code == "insufficientPermissions",
		code == "cannotDownloadFile", code == "downloadRestriction", code == "fileNotDownloadable":
		return attentionf("%s", err.Error())
	case googleapi.StatusOf(err) == 401:
		// Access token tetap ditolak sesudah refresh: izin bermasalah.
		w.markLinkNeedsRelink(ctx, task, link, err)
		return attentionf("Izin Google ditolak (401) walau token sudah diperbarui. Minta admin menautkan ulang akun ini, lalu ulangi tugas.")
	case googleapi.IsRetryable(err):
		return &taskError{kind: outcomeRetry, msg: err.Error(),
			retryAfter: googleapi.RetryAfterOf(err)}
	default:
		var apiErr *googleapi.Error
		if !errors.As(err, &apiErr) {
			// Bukan penolakan Google: galat lokal (database dsb.)
			// bersifat sementara dan pesannya tidak ditampilkan mentah.
			return retryf("AwanPlod bermasalah sementara di sisi server. Mencoba lagi otomatis.")
		}
		return failedf("%s", err.Error())
	}
}

func (w *Worker) markLinkNeedsRelink(ctx context.Context, task store.Task, link linkKind, cause error) {
	status, message := googleauth.StatusFromError(cause)
	if status != store.StatusNeedsRelink {
		status = store.StatusNeedsRelink
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	switch link {
	case linkChannel:
		if task.ChannelID != 0 {
			_ = w.store.UpdateChannelStatus(recordCtx, task.ChannelID, status, message)
		}
	}
}

// --- Sumber access token per tautan ---

type tokenSource struct {
	worker    *Worker
	task      store.Task
	link      linkKind
	token     string
	fetchedAt time.Time
}

// get mengembalikan access token channel yang masih segar; force
// memaksa refresh (sesudah 401). Refresh selalu lewat googleauth dan
// membaca baris channel terbaru (token rotasi tersimpan di sana).
// File Drive tidak butuh access token: link berbagi diunduh lewat
// googleapi.ShareDownloader (endpoint publik usercontent).
func (t *tokenSource) get(ctx context.Context, force bool) (string, error) {
	if !force && t.token != "" && t.worker.now().Sub(t.fetchedAt) < t.worker.opts.TokenMaxAge {
		return t.token, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, t.worker.opts.RequestTimeout)
	defer cancel()
	var token string
	var err error
	switch t.link {
	case linkChannel:
		ch, ferr := t.worker.store.ChannelByID(callCtx, t.task.ChannelID)
		if errors.Is(ferr, store.ErrNotFound) {
			return "", errLinkGone
		}
		if ferr != nil {
			return "", ferr
		}
		token, err = t.worker.tokens.AccessTokenFor(callCtx,
			secretbox.ContextChannelRefreshToken, ch.RefreshTokenEnc, googleapi.UploadScopes)
		if err == nil {
			_ = t.worker.store.UpdateChannelStatus(callCtx, ch.ID, store.StatusConnected, "")
		}
	}
	if err != nil {
		return "", err
	}
	t.token = token
	t.fetchedAt = t.worker.now()
	return token, nil
}

// call menjalankan satu panggilan Google dengan access token segar;
// 401 memaksa refresh sekali lalu panggilan diulang (untuk panggilan
// yang aman diulang: baca metadata/unduh rentang/thumbnail/update/
// buka sesi). PUT chunk tidak lewat sini karena sesudah 401 offset
// sesi harus ditanyakan dulu sebelum mengirim ulang.
func call[T any](ctx context.Context, src *tokenSource, fn func(ctx context.Context, token string) (T, error)) (T, error) {
	token, err := src.get(ctx, false)
	if err != nil {
		var zero T
		return zero, err
	}
	callCtx, cancel := context.WithTimeout(ctx, src.worker.opts.RequestTimeout)
	result, err := fn(callCtx, token)
	cancel()
	if googleapi.StatusOf(err) != 401 || ctx.Err() != nil {
		return result, err
	}
	token, err = src.get(ctx, true)
	if err != nil {
		var zero T
		return zero, err
	}
	callCtx, cancel = context.WithTimeout(ctx, src.worker.opts.RequestTimeout)
	defer cancel()
	return fn(callCtx, token)
}

// driveCall menjalankan satu panggilan unduhan link berbagi dengan
// batas waktu per panggilan yang sama seperti panggilan Google lain.
// Tidak ada access token/refresh di jalur ini.
func driveCall[T any](w *Worker, ctx context.Context, fn func(ctx context.Context) (T, error)) (T, error) {
	callCtx, cancel := context.WithTimeout(ctx, w.opts.RequestTimeout)
	defer cancel()
	return fn(callCtx)
}

// --- Pemrosesan satu tugas ---

// ownerInactive menahan tugas bila akun pemiliknya dinonaktifkan
// admin: worker tidak upload atas nama akun nonaktif. Yang diperiksa
// owner tugas DAN owner channel (owner tugas bisa admin/0 untuk
// channel legacy yang baru dipasangkan ke akun lain; owner channel
// nonaktif tetap menahan upload ke channel-nya). Dipanggil di awal
// proses, di batas chunk (chunk yang sedang berjalan selesai dulu,
// sesi upload dipertahankan), dan sebelum finalize.
func (w *Worker) ownerInactive(ctx context.Context, task store.Task) *taskError {
	ownerIDs := []int64{}
	if task.OwnerUserID > 0 {
		ownerIDs = append(ownerIDs, task.OwnerUserID)
	}
	if task.ChannelID > 0 {
		channel, err := w.store.ChannelByID(ctx, task.ChannelID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return retryf("Database AwanPlod bermasalah sementara. Mencoba lagi otomatis.")
		}
		if err == nil && channel.OwnerUserID > 0 &&
			channel.OwnerUserID != task.OwnerUserID {
			ownerIDs = append(ownerIDs, channel.OwnerUserID)
		}
	}
	for _, ownerID := range ownerIDs {
		owner, err := w.store.UserByID(ctx, ownerID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return retryf("Database AwanPlod bermasalah sementara. Mencoba lagi otomatis.")
		}
		if !owner.Active {
			return attentionf("Akun pemilik tugas ini sedang dinonaktifkan admin, jadi upload ditahan. Sesudah akun diaktifkan lagi, tugas ini bisa dilanjutkan/di ulangi.")
		}
	}
	return nil
}

func (w *Worker) process(ctx context.Context, task store.Task) *taskError {
	if terr := w.ownerInactive(ctx, task); terr != nil {
		return terr
	}
	if task.ChannelID == 0 {
		return attentionf("Channel tugas ini sudah diputuskan dari AwanPlod. Tautkan ulang channel yang sama dari halaman Channel; tugas ini tersambung kembali lalu bisa diulangi.")
	}
	channelSrc := &tokenSource{worker: w, task: task, link: linkChannel}
	drive := w.google.NewShareDownloader()

	for reupload := 0; ; reupload++ {
		if task.YouTubeVideoID == "" {
			for restart := 0; ; restart++ {
				terr := w.uploadVideo(ctx, task, channelSrc, drive)
				if terr == nil {
					break
				}
				if terr.kind != outcomeRestartSession {
					return terr
				}
				if restart >= maxSessionRestarts {
					return retryf("Sesi upload YouTube berulang kali kedaluwarsa. Mencoba lagi otomatis dengan sesi baru.")
				}
				fresh, err := w.store.TaskByID(ctx, task.ID)
				if err != nil {
					return retryf("Database AwanPlod bermasalah sementara. Mencoba lagi otomatis.")
				}
				task = fresh
			}
			fresh, err := w.store.TaskByID(ctx, task.ID)
			if err != nil {
				return retryf("Database AwanPlod bermasalah sementara. Mencoba lagi otomatis.")
			}
			task = fresh
			if task.Status == store.TaskNeedsAttention {
				// Video tercatat sesudah pembatalan: status + pesan sudah
				// dicatat RecordTaskYouTubeVideo, jangan ditimpa.
				return errNone
			}
		}
		terr := w.finalize(ctx, task, channelSrc, drive)
		if terr == nil || terr.kind != outcomeReupload {
			return terr
		}
		if reupload >= 1 {
			return attentionf("Video tugas ini berulang kali tidak ditemukan lagi di YouTube sesudah diupload ulang. Periksa YouTube Studio, lalu ulangi tugas ini.")
		}
		fresh, err := w.store.TaskByID(ctx, task.ID)
		if err != nil {
			return retryf("Database AwanPlod bermasalah sementara. Mencoba lagi otomatis.")
		}
		task = fresh
	}
}

// uploadVideo menjalankan tahap streaming sampai video tercatat di DB.
// Mengembalikan nil hanya bila youtube_video_id sudah tersimpan.
func (w *Worker) uploadVideo(ctx context.Context, task store.Task, channelSrc *tokenSource, drive *googleapi.ShareDownloader) *taskError {
	sessionEnc, offset, err := w.store.TaskUploadSession(ctx, task.ID)
	if err != nil {
		return retryf("Database AwanPlod bermasalah sementara. Mencoba lagi otomatis.")
	}
	sessionURI := ""
	if sessionEnc != "" {
		plain, derr := w.box.Decrypt(secretbox.ContextUploadSessionURI, sessionEnc)
		if derr == nil {
			sessionURI = plain
		} else {
			// AWANPLOD_SECRET berganti: sesi lama tidak bisa dibuka.
			// Buang dan mulai sesi baru (video belum ada).
			_ = w.store.ClearUploadSession(ctx, task.ID)
			offset = 0
		}
	}

	// Sesi lama yang publishAt terikatnya sudah lewat/terlalu mepet
	// dibanding jadwal tugas sekarang: menyelesaikan sesi itu bisa
	// menayangkan video langsung sebelum sinkron jadwal sempat jalan.
	// Buang sesi, mulai baru dengan publishAt tugas. Ini cek di awal
	// resume; cek penentu ada tepat sebelum PUT chunk final di
	// pumpChunks (finalChunkGuard), karena upload yang lambat bisa
	// melewati publishAt terikat sesudah cek awal ini lolos.
	if sessionURI != "" && !task.SyncedPublishAt.IsZero() &&
		(!task.SyncedPublishAt.After(w.now()) ||
			(task.SyncedPublishAt.Before(w.now().Add(finalChunkMargin)) &&
				!task.SyncedPublishAt.Equal(task.PublishAt))) {
		if err := w.store.ClearUploadSession(ctx, task.ID); err != nil {
			return w.classify(ctx, task, linkNone, err)
		}
		sessionURI = ""
		offset = 0
	}
	if terr := w.scheduleGuard(task, sessionURI != ""); terr != nil {
		return terr
	}

	// Metadata file link berbagi dulu: ukuran/MIME.
	videoRef := googleapi.ShareRef{ID: task.DriveVideoFileID, ResourceKey: task.DriveVideoResourceKey}
	meta, err := driveCall(w, ctx, func(callCtx context.Context) (googleapi.DriveFile, error) {
		return drive.Metadata(callCtx, videoRef)
	})
	if err != nil {
		return w.classifyMsg(ctx, task, linkNone, err,
			"File video tidak ditemukan lewat link Google Drive tugas ini (mungkin dihapus). Periksa link dan pastikan file dibagikan sebagai siapa saja yang memiliki link, lalu ulangi.")
	}
	if terr := validateVideoMetadata(meta); terr != nil {
		return terr
	}

	// File berubah sejak sesi dibuat (ukuran beda): byte lama di
	// sesi tidak lagi cocok, mulai sesi baru dari awal.
	if sessionURI != "" && task.DriveSize > 0 && task.DriveSize != meta.Size {
		if err := w.store.ClearUploadSession(ctx, task.ID); err != nil {
			return w.classify(ctx, task, linkNone, err)
		}
		sessionURI = ""
		offset = 0
		if terr := w.scheduleGuard(task, false); terr != nil {
			return terr
		}
	}
	if offset > meta.Size {
		if err := w.store.ClearUploadSession(ctx, task.ID); err != nil {
			return w.classify(ctx, task, linkNone, err)
		}
		sessionURI = ""
		offset = 0
	}
	if err := w.store.SaveDriveMetadata(ctx, task.ID, meta.Size, meta.MimeType); err != nil {
		return w.classify(ctx, task, linkNone, err)
	}
	if err := w.store.SaveUploadProgress(ctx, task.ID, store.TaskUploading, offset, meta.Size, false); err != nil {
		return w.classify(ctx, task, linkNone, err)
	}

	// Sesi lama: tanya offset Google dulu agar byte yang sudah
	// diterima tidak dikirim ulang (restart/putus sebelumnya).
	if sessionURI != "" {
		progress, err := call(ctx, channelSrc, func(callCtx context.Context, token string) (googleapi.UploadProgress, error) {
			return w.google.QueryUploadOffset(callCtx, token, sessionURI, meta.Size)
		})
		if err != nil {
			if googleapi.CodeOf(err) == "session_not_found" {
				_ = w.store.ClearUploadSession(ctx, task.ID)
				return &taskError{kind: outcomeRestartSession}
			}
			return w.classify(ctx, task, linkChannel, err)
		}
		if progress.Done {
			// Video sudah terlanjur ada (chunk final diterima Google
			// pada jalan sebelumnya, ack-nya hilang): tidak bisa
			// dicegah di hulu lagi. finalize menyinkronkan jadwal
			// secepatnya dan memperingatkan jujur bila jadwal lama
			// sudah lewat sebelum sinkron.
			return w.recordVideo(ctx, task, progress.VideoID)
		}
		if progress.Offset > meta.Size {
			_ = w.store.ClearUploadSession(ctx, task.ID)
			return &taskError{kind: outcomeRestartSession}
		}
		if progress.Offset != offset {
			progressed := progress.Offset > offset
			offset = progress.Offset
			if err := w.store.SaveUploadProgress(ctx, task.ID, store.TaskUploading, offset, meta.Size, progressed); err != nil {
				return w.classify(ctx, task, linkNone, err)
			}
		}
	}

	// Sesi baru: cek jadwal sekali lagi tepat sebelum insert.
	if sessionURI == "" {
		if terr := w.scheduleGuard(task, false); terr != nil {
			return terr
		}
		uri, err := call(ctx, channelSrc, func(callCtx context.Context, token string) (string, error) {
			return w.google.StartResumableUpload(callCtx, token, googleapi.VideoMetadata{
				Title:             task.Title,
				Description:       task.Description,
				Tags:              task.Tags,
				CategoryID:        task.CategoryID,
				PublishAt:         task.PublishAt,
				MadeForKids:       task.MadeForKids,
				ContainsSynthetic: task.ContainsSynthetic,
			}, meta.Size, meta.MimeType)
		})
		if err != nil {
			return w.classify(ctx, task, linkChannel, err)
		}
		enc, err := w.box.Encrypt(secretbox.ContextUploadSessionURI, uri)
		if err != nil {
			return retryf("AwanPlod gagal menyimpan sesi upload. Mencoba lagi otomatis.")
		}
		if err := w.store.SaveUploadSession(ctx, task.ID, enc, task.PublishAt); err != nil {
			return w.classify(ctx, task, linkNone, err)
		}
		sessionURI = uri
		offset = 0
		task.SyncedPublishAt = task.PublishAt
	}

	return w.pumpChunks(ctx, task, channelSrc, drive, meta, sessionURI, offset)
}

// scheduleGuard menahan tugas yang jadwalnya sudah lewat/terlalu
// mepet. Sesi baru wajib >=30 menit lagi; sesi yang sudah berjalan
// (dimulai saat jadwal masih layak) boleh dilanjutkan selama jadwal
// belum lewat, karena publishAt-nya sudah terikat di insert dan video
// tetap private sampai jadwal itu.
func (w *Worker) scheduleGuard(task store.Task, resuming bool) *taskError {
	now := w.now()
	if resuming {
		if task.PublishAt.After(now) {
			return nil
		}
		return attentionf("Jadwal tayang tugas ini sudah lewat selagi upload belum selesai. Edit jadwal ke waktu yang lebih jauh, lalu ulangi; upload dilanjutkan dari byte terakhir.")
	}
	if !task.PublishAt.Before(now.Add(minPublishLead)) {
		return nil
	}
	return attentionf("Jadwal tayang tugas ini sudah lewat atau kurang dari 30 menit lagi, jadi upload ditahan agar video tidak tayang langsung. Edit jadwal ke waktu yang lebih jauh, lalu ulangi.")
}

func validateVideoMetadata(meta googleapi.DriveFile) *taskError {
	if meta.MimeType == "application/vnd.google-apps.folder" {
		return failedf("Link Drive tugas ini menunjuk folder, bukan file video. Buat tugas baru dengan link file videonya.")
	}
	// application/octet-stream dari fallback usercontent berarti MIME
	// tidak diketahui (nama file tanpa ekstensi dikenal); terima dan
	// biarkan YouTube menilai isinya, daripada menolak video sah.
	if !strings.HasPrefix(meta.MimeType, "video/") && meta.MimeType != "application/octet-stream" {
		return failedf("File Drive tugas ini bukan video (tipe %s). Buat tugas baru dengan link file video.", meta.MimeType)
	}
	if meta.Size <= 0 {
		return failedf("Ukuran file video di Drive kosong atau tidak terbaca. Periksa file-nya di Drive, lalu buat tugas baru.")
	}
	if !meta.CanDownload {
		return attentionf("File video di Drive tidak boleh diunduh lewat link berbaginya (pemilik membatasi unduhan). Minta pemilik mengizinkan unduhan untuk siapa saja yang memiliki link, lalu ulangi.")
	}
	return nil
}

// pumpChunks memompa chunk Drive→YouTube sampai video selesai.
// Satu buffer chunk dipakai ulang; tidak ada file utuh di disk/memori.
func (w *Worker) pumpChunks(ctx context.Context, task store.Task, channelSrc *tokenSource, drive *googleapi.ShareDownloader, meta googleapi.DriveFile, sessionURI string, offset int64) *taskError {
	buf := make([]byte, w.opts.ChunkSize)
	failures := 0

	for offset < meta.Size {
		if ctx.Err() != nil {
			return errShutdown
		}
		if terr := w.checkStillOurs(ctx, task.ID); terr != nil {
			return terr
		}
		n := w.opts.ChunkSize
		if remaining := meta.Size - offset; remaining < n {
			n = remaining
		}
		chunk := buf[:n]

		// Ambil rentang file link berbagi.
		videoRef := googleapi.ShareRef{ID: task.DriveVideoFileID, ResourceKey: task.DriveVideoResourceKey}
		_, err := driveCall(w, ctx, func(callCtx context.Context) (struct{}, error) {
			return struct{}{}, drive.DownloadRange(callCtx, videoRef, offset, meta.Size, chunk)
		})
		if err != nil {
			switch googleapi.CodeOf(err) {
			case "drive_short_read", "drive_range_mismatch", "drive_range_ignored":
				return failedf("%s", err.Error())
			}
			terr := w.classifyMsg(ctx, task, linkNone, err,
				"File video tidak ditemukan lagi lewat link Google Drive tugas ini. Periksa link dan pengaturan berbaginya, lalu ulangi; upload dilanjutkan dari byte terakhir.")
			if terr.kind != outcomeRetry {
				return terr
			}
			failures++
			if failures > w.opts.MaxChunkFailures {
				return terr
			}
			if terr.retryAfter > maxChunkRetrySleep {
				// Retry-After panjang: kembali antre (offset sesi
				// dipertahankan), jangan tidur memblokir worker.
				return terr
			}
			if err := w.opts.Sleep(ctx, max(chunkBackoff(failures), terr.retryAfter)); err != nil {
				return errShutdown
			}
			continue
		}

		// Batal yang masuk selagi chunk diunduh menghentikan worker
		// sebelum chunk itu dikirim.
		if terr := w.checkStillOurs(ctx, task.ID); terr != nil {
			return terr
		}
		// Kirim chunk yang sama ke sesi YouTube.
		token, err := channelSrc.get(ctx, false)
		if err != nil {
			return w.classify(ctx, task, linkChannel, err)
		}
		// Chunk final adalah satu-satunya PUT yang menciptakan video:
		// cek jadwal tepat sebelum mengirimnya (sesudah unduh Drive
		// dan refresh token, titik terakhir sebelum PUT). Upload
		// lambat/edit jadwal selagi antre bisa membuat publishAt
		// terikat sesi sudah lewat/mepet pada titik ini walau cek di
		// awal resume lolos.
		if offset+n >= meta.Size {
			if terr := w.finalChunkGuard(ctx, task); terr != nil {
				return terr
			}
		}
		callCtx, cancel := context.WithTimeout(ctx, w.opts.RequestTimeout)
		progress, putErr := w.google.UploadChunk(callCtx, token, sessionURI, offset, meta.Size, meta.MimeType, chunk)
		cancel()

		if putErr == nil {
			if progress.Done {
				return w.recordVideo(ctx, task, progress.VideoID)
			}
			ack := progress.Offset
			if ack > meta.Size {
				ack = meta.Size
			}
			if ack <= offset {
				// Tidak ada kemajuan: jangan berputar selamanya.
				if ack < offset {
					offset = ack
					_ = w.store.SaveUploadProgress(ctx, task.ID, store.TaskUploading, offset, meta.Size, false)
				}
				failures++
				if failures > w.opts.MaxChunkFailures {
					return retryf("Google belum mengakui potongan upload berikutnya. Mencoba lagi otomatis dari byte terakhir yang diakui.")
				}
				if err := w.opts.Sleep(ctx, chunkBackoff(failures)); err != nil {
					return errShutdown
				}
				continue
			}
			offset = ack
			failures = 0
			if err := w.store.SaveUploadProgress(ctx, task.ID, store.TaskUploading, offset, meta.Size, true); err != nil {
				return w.classify(ctx, task, linkNone, err)
			}
			continue
		}

		// PUT gagal.
		if ctx.Err() != nil {
			return errShutdown
		}
		if googleapi.CodeOf(putErr) == "session_not_found" {
			_ = w.store.ClearUploadSession(ctx, task.ID)
			return &taskError{kind: outcomeRestartSession}
		}
		if googleapi.StatusOf(putErr) == 401 {
			// Token kedaluwarsa di tengah upload panjang: refresh lalu
			// tanya offset sebelum mengirim apa pun lagi.
			if _, err := channelSrc.get(ctx, true); err != nil {
				return w.classify(ctx, task, linkChannel, err)
			}
		} else {
			terr := w.classify(ctx, task, linkChannel, putErr)
			if terr.kind != outcomeRetry {
				return terr
			}
			if terr.retryAfter > maxChunkRetrySleep {
				// Hormati Retry-After panjang dengan kembali antre;
				// percobaan berikut menanyakan offset sesi lebih dulu
				// sebelum mengirim apa pun, jadi tidak menebak byte.
				return terr
			}
			if terr.retryAfter > 0 {
				if err := w.opts.Sleep(ctx, terr.retryAfter); err != nil {
					return errShutdown
				}
			}
		}
		// Putus/5xx/401: tanya offset sesi. Byte yang sudah diterima
		// Google tidak dikirim ulang; bila tanya offset pun gagal,
		// jangan menebak — kembali antre, percobaan berikut menanyakan
		// offset lebih dulu.
		progress, qerr := call(ctx, channelSrc, func(callCtx context.Context, token string) (googleapi.UploadProgress, error) {
			return w.google.QueryUploadOffset(callCtx, token, sessionURI, meta.Size)
		})
		if qerr != nil {
			if googleapi.CodeOf(qerr) == "session_not_found" {
				_ = w.store.ClearUploadSession(ctx, task.ID)
				return &taskError{kind: outcomeRestartSession}
			}
			terr := w.classify(ctx, task, linkChannel, qerr)
			if terr.kind != outcomeRetry {
				return terr
			}
			// PUT ulang tanpa kepastian offset bisa menabrak byte yang
			// sudah diterima Google. Kembali antre lebih aman; query
			// offset di awal percobaan berikut yang menentukan titik
			// lanjut, dengan backoff antarpercobaan.
			return terr
		}
		if progress.Done {
			return w.recordVideo(ctx, task, progress.VideoID)
		}
		ack := progress.Offset
		if ack > meta.Size {
			ack = meta.Size
		}
		if ack > offset {
			offset = ack
			failures = 0
			if err := w.store.SaveUploadProgress(ctx, task.ID, store.TaskUploading, offset, meta.Size, true); err != nil {
				return w.classify(ctx, task, linkNone, err)
			}
			continue
		}
		if ack < offset {
			offset = ack
			_ = w.store.SaveUploadProgress(ctx, task.ID, store.TaskUploading, offset, meta.Size, false)
		}
		// Google mengonfirmasi chunk belum diterima: kirim ulang aman.
		failures++
		if failures > w.opts.MaxChunkFailures {
			return retryf("Koneksi ke YouTube putus di tengah upload. Mencoba lagi otomatis dari byte terakhir yang diakui Google.")
		}
		if err := w.opts.Sleep(ctx, chunkBackoff(failures)); err != nil {
			return errShutdown
		}
	}

	// Semua byte diakui tetapi belum ada ID video (308 penuh): tanya
	// sesi sekali lagi. Penciptaan video sudah dipicu PUT chunk final
	// yang lolos finalChunkGuard; query ini hanya mengambil hasilnya.
	progress, err := call(ctx, channelSrc, func(callCtx context.Context, token string) (googleapi.UploadProgress, error) {
		return w.google.QueryUploadOffset(callCtx, token, sessionURI, meta.Size)
	})
	if err != nil {
		if googleapi.CodeOf(err) == "session_not_found" {
			_ = w.store.ClearUploadSession(ctx, task.ID)
			return &taskError{kind: outcomeRestartSession}
		}
		return w.classify(ctx, task, linkChannel, err)
	}
	if progress.Done {
		return w.recordVideo(ctx, task, progress.VideoID)
	}
	return retryf("Semua byte sudah terkirim tetapi Google belum menyelesaikan upload. Mencoba lagi otomatis untuk mengambil hasil akhirnya.")
}

// finalChunkGuard adalah cek penentu tepat sebelum PUT chunk final,
// satu-satunya PUT yang menciptakan video di YouTube dengan
// publishAt yang terikat saat sesi dibuka (SyncedPublishAt).
//
//   - Masih >=finalChunkMargin sebelum SyncedPublishAt: kirim seperti
//     biasa (video private terjadwal, sinkron/thumbnail menyusul).
//   - SyncedPublishAt sudah lewat atau di dalam margin, dan berbeda
//     dari PublishAt tugas sekarang (jadwal diedit selagi antre,
//     mis. dimundurkan): menyelesaikan sesi ini bisa menayangkan
//     video langsung pada jadwal lama sebelum sinkron sempat jalan.
//     Chunk final tidak dikirim; sesi dibuang dan pemrosesan diulang
//     dengan sesi baru ber-publishAt tugas (scheduleGuard sesi baru
//     tetap berlaku di sana). SyncedPublishAt kosong (sesi tanpa
//     catatan jadwal terikat, tidak terjadi lewat jalur normal)
//     diperlakukan sama: jadwal terikatnya tidak diketahui, jangan
//     selesaikan membabi buta.
//   - SyncedPublishAt == PublishAt dan sudah lewat/di dalam margin
//     (upload lambat melewati jadwalnya sendiri): tahan
//     perlu_perhatian minta edit jadwal, sesi tidak diselesaikan.
//     Sesudah jadwal diedit + diulangi, sesi lama ini dibuang di cek
//     awal resume (publishAt terikatnya sudah mepet/lewat dan beda
//     dari jadwal baru) dan upload mulai sesi baru.
func (w *Worker) finalChunkGuard(ctx context.Context, task store.Task) *taskError {
	synced := task.SyncedPublishAt
	if !synced.IsZero() && !w.now().After(synced.Add(-finalChunkMargin)) {
		return nil
	}
	if synced.IsZero() || !synced.Equal(task.PublishAt) {
		if err := w.store.ClearUploadSession(ctx, task.ID); err != nil {
			return w.classify(ctx, task, linkNone, err)
		}
		w.opts.Logger.Printf("worker: tugas %d sesi upload dibuang sebelum chunk final (jadwal terikat sesi sudah lewat/mepet dan beda dari jadwal tugas), mulai sesi baru", task.ID)
		return &taskError{kind: outcomeRestartSession}
	}
	return attentionf("Jadwal tayang tugas ini sudah lewat atau kurang dari 5 menit lagi selagi upload belum selesai, jadi chunk final ditahan agar video tidak tayang langsung sebelum thumbnail siap. Edit jadwal ke waktu yang lebih jauh, lalu ulangi; upload akan dimulai ulang dengan sesi baru karena jadwal terikat sesi lama sudah mepet.")
}

func chunkBackoff(failures int) time.Duration {
	d := time.Second << (failures - 1)
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

// checkStillOurs memastikan tugas masih milik worker di batas chunk:
// dibatalkan pengguna → berhenti bersih; tautan diputus di tengah →
// perlu perhatian (sesi dipertahankan untuk dilanjutkan sesudah
// tautan yang sama ditautkan ulang).
func (w *Worker) checkStillOurs(ctx context.Context, taskID int64) *taskError {
	fresh, err := w.store.TaskByID(ctx, taskID)
	if err != nil {
		return retryf("Database AwanPlod bermasalah sementara. Mencoba lagi otomatis.")
	}
	switch fresh.Status {
	case store.TaskCancelled:
		return errCancelled
	case store.TaskFetching, store.TaskUploading, store.TaskThumbnail:
	default:
		return errCancelled
	}
	if terr := w.ownerInactive(ctx, fresh); terr != nil {
		return terr
	}
	if fresh.ChannelID == 0 {
		return attentionf("Channel tugas ini diputuskan di tengah upload. Tautkan ulang channel yang sama dari halaman Channel; upload dilanjutkan dari byte terakhir sesudah tugas diulangi.")
	}
	return nil
}

// recordVideo menyimpan youtube_video_id + link Studio segera sesudah
// Google menyelesaikan upload, sebelum thumbnail/sinkron jadwal.
func (w *Worker) recordVideo(ctx context.Context, task store.Task, videoID string) *taskError {
	studioURL := "https://studio.youtube.com/video/" + videoID + "/edit"
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	err := w.store.RecordTaskYouTubeVideo(recordCtx, task.ID, videoID, studioURL)
	cancel()
	if err != nil {
		return retryf("Video sudah terupload ke YouTube tetapi AwanPlod gagal mencatatnya. Periksa YouTube Studio; jangan buat tugas baru untuk file ini.")
	}
	return nil
}

// resetForReupload dipanggil bila YouTube menjawab video tercatat
// tidak ditemukan lagi (dihapus di Studio): kosongkan catatan video
// dan minta process mengupload ulang dari link Drive, bukan buntu
// di tahap thumbnail/sinkron.
func (w *Worker) resetForReupload(ctx context.Context, task store.Task) *taskError {
	if err := w.store.ResetTaskForReupload(ctx, task.ID); err != nil {
		return w.classify(ctx, task, linkNone, err)
	}
	w.opts.Logger.Printf("worker: tugas %d video %s tidak ditemukan lagi di YouTube, mengupload ulang dari Drive", task.ID, task.YouTubeVideoID)
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_ = w.store.LogActivity(recordCtx, store.ActivityEntry{
		UserID: task.OwnerUserID, ActorLabel: "worker",
		Action:  "upload_ulang",
		Message: fmt.Sprintf("Video %q tidak ditemukan lagi di YouTube (mungkin dihapus di Studio); AwanPlod mengupload ulang dari Google Drive.", task.Title),
		TaskID:  task.ID, ChannelID: task.ChannelID,
	})
	return &taskError{kind: outcomeReupload}
}

// finalize menjalankan tahap sesudah video ada: sinkron jadwal bila
// berubah sejak insert/update terakhir, lalu thumbnail bila ada dan
// belum terpasang. Mengulangi tugas gagal di tahap ini tidak pernah
// mengupload ulang video.
func (w *Worker) finalize(ctx context.Context, task store.Task, channelSrc *tokenSource, drive *googleapi.ShareDownloader) *taskError {
	if terr := w.ownerInactive(ctx, task); terr != nil {
		return terr
	}
	needSync := task.SyncedPublishAt.IsZero() || !task.SyncedPublishAt.Equal(task.PublishAt)
	needThumbnail := task.DriveThumbnailFileID != "" && !task.ThumbnailDone

	stage := store.TaskUploading
	if needThumbnail {
		stage = store.TaskThumbnail
	}
	if err := w.store.SetWorkerStage(ctx, task.ID, stage); err != nil {
		return w.classify(ctx, task, linkNone, err)
	}

	// mayHaveAired: jadwal lama terikat di YouTube sudah lewat (atau
	// tidak tercatat) sebelum sinkron ke jadwal tugas selesai, jadi
	// video mungkin sempat tayang pada jadwal lama. Sinkron tetap
	// dijalankan secepatnya, tetapi hasilnya tidak dilaporkan
	// selesai diam-diam.
	mayHaveAired := false
	if needSync {
		if task.PublishAt.Before(w.now().Add(scheduleSyncLead)) {
			// Video sudah terlanjur ada dengan jadwal lama: pesan
			// harus jujur video bisa tayang pada jadwal lama itu,
			// bukan seolah menahan sinkron berarti aman.
			return attentionf("Video sudah terupload, tetapi jadwal barunya sudah lewat atau kurang dari 30 menit lagi sehingga tidak disinkronkan ke YouTube. %s Periksa YouTube Studio sekarang; edit jadwal ke waktu yang lebih jauh lalu ulangi, atau atur langsung di YouTube Studio.",
				w.oldScheduleClause(task))
		}
		_, err := call(ctx, channelSrc, func(callCtx context.Context, token string) (struct{}, error) {
			return struct{}{}, w.google.UpdateVideoSchedule(callCtx, token, task.YouTubeVideoID,
				task.PublishAt, task.MadeForKids, task.ContainsSynthetic)
		})
		if err != nil {
			if googleapi.IsNotFound(err) {
				return w.resetForReupload(ctx, task)
			}
			terr := w.classify(ctx, task, linkChannel, err)
			if task.SyncedPublishAt.IsZero() || !task.SyncedPublishAt.After(w.now()) {
				appendWarning(terr, w.oldScheduleClause(task)+" Periksa YouTube Studio sekarang.")
			}
			return terr
		}
		if err := w.store.MarkScheduleSynced(ctx, task.ID, task.PublishAt); err != nil {
			return w.classify(ctx, task, linkNone, err)
		}
		mayHaveAired = task.SyncedPublishAt.IsZero() || !task.SyncedPublishAt.After(w.now())
	}

	if needThumbnail {
		if terr := w.installThumbnail(ctx, task, channelSrc, drive); terr != nil {
			if mayHaveAired {
				appendWarning(terr, "Jadwal lama di YouTube juga sudah lewat sebelum sinkron selesai, jadi video mungkin sempat tayang pada jadwal lama; periksa YouTube Studio.")
			}
			return terr
		}
	}
	// Playlist terakhir: kegagalannya tidak menggagalkan upload.
	playlistWarning := w.installPlaylist(ctx, task, channelSrc)
	if mayHaveAired {
		terr := attentionf("Video sudah terupload dan jadwalnya sekarang sudah disinkronkan ke jadwal tugas, tetapi %s Periksa YouTube Studio; bila sudah aman, ulangi tugas ini untuk menandainya selesai.",
			lowerFirst(w.oldScheduleClause(task)))
		if playlistWarning != "" {
			appendWarning(terr, playlistWarning)
		}
		return terr
	}
	if playlistWarning != "" {
		return &taskError{kind: outcomeDoneWarning, msg: playlistWarning}
	}
	return nil
}

// installPlaylist memasukkan video ke playlist pilihan tugas.
// Mengembalikan "" bila berhasil/tidak ada playlist, atau pesan
// peringatan bila gagal (tugas tetap selesai; bisa diulangi manual
// dari detail tugas). Idempoten: playlist baru yang sudah dibuat
// ID-nya tersimpan sebelum item dimasukkan, dan keberadaan video
// di playlist dicek dulu sebelum insert.
func (w *Worker) installPlaylist(ctx context.Context, task store.Task, channelSrc *tokenSource) string {
	if task.PlaylistMode == "" || task.PlaylistStatus == "done" {
		return ""
	}
	fail := func(msg string) string {
		warning := fmt.Sprintf("Video selesai terjadwal, tetapi gagal masuk playlist %q: %s Ulangi tugas ini dari halaman detail untuk mencoba lagi playlist-nya; video tidak diupload ulang.", task.PlaylistTitle, msg)
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if err := w.store.MarkPlaylistFailed(recordCtx, task.ID, warning); err != nil {
			w.opts.Logger.Printf("worker: mencatat kegagalan playlist tugas %d gagal: %v", task.ID, err)
		}
		if err := w.store.LogActivity(recordCtx, store.ActivityEntry{
			UserID: task.OwnerUserID, ActorLabel: "worker",
			Action: "playlist_gagal", Message: warning,
			TaskID: task.ID, ChannelID: task.ChannelID,
		}); err != nil {
			w.opts.Logger.Printf("worker: mencatat log playlist tugas %d gagal: %v", task.ID, err)
		}
		return warning
	}
	playlistID := task.PlaylistID
	if task.PlaylistMode == "new" && playlistID == "" {
		id, err := call(ctx, channelSrc, func(callCtx context.Context, token string) (string, error) {
			return w.google.CreatePlaylist(callCtx, token, task.PlaylistTitle, task.PlaylistPrivacy)
		})
		if err != nil {
			return fail(err.Error())
		}
		playlistID = id
		if err := w.store.SavePlaylistID(ctx, task.ID, playlistID); err != nil {
			return fail("Playlist sudah dibuat di YouTube tetapi AwanPlod gagal mencatatnya.")
		}
	}
	if playlistID == "" {
		return fail("Playlist tujuan tidak tercatat.")
	}
	contains, err := call(ctx, channelSrc, func(callCtx context.Context, token string) (bool, error) {
		return w.google.PlaylistContainsVideo(callCtx, token, playlistID, task.YouTubeVideoID)
	})
	if err != nil {
		return fail(err.Error())
	}
	if !contains {
		_, err = call(ctx, channelSrc, func(callCtx context.Context, token string) (struct{}, error) {
			return struct{}{}, w.google.AddVideoToPlaylist(callCtx, token, playlistID, task.YouTubeVideoID)
		})
		if err != nil {
			return fail(err.Error())
		}
	}
	if err := w.store.MarkPlaylistDone(ctx, task.ID); err != nil {
		return fail("Video sudah masuk playlist tetapi AwanPlod gagal mencatatnya.")
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err := w.store.LogActivity(recordCtx, store.ActivityEntry{
		UserID: task.OwnerUserID, ActorLabel: "worker",
		Action:  "playlist_selesai",
		Message: fmt.Sprintf("Video %q masuk playlist %q.", task.Title, task.PlaylistTitle),
		TaskID:  task.ID, ChannelID: task.ChannelID,
	}); err != nil {
		w.opts.Logger.Printf("worker: mencatat log playlist tugas %d gagal: %v", task.ID, err)
	}
	return ""
}

// oldScheduleClause menjelaskan keadaan jadwal lama yang masih
// terikat di YouTube untuk video yang sudah ada, sejujur-jujurnya:
// menahan/gagal menyinkronkan tidak membatalkan jadwal lama itu.
func (w *Worker) oldScheduleClause(task store.Task) string {
	synced := task.SyncedPublishAt
	switch {
	case synced.IsZero():
		return "Jadwal lama yang terikat di YouTube tidak tercatat di AwanPlod, jadi video bisa tayang pada jadwal lama itu."
	case !synced.After(w.now()):
		return "Jadwal lama di YouTube sudah lewat, jadi video bisa sudah tayang pada jadwal lama itu."
	case synced.Before(task.PublishAt):
		return "Video masih terikat jadwal lama yang lebih awal dari jadwal tugas, jadi bisa tayang pada jadwal lama itu bila tidak diubah sebelum waktunya."
	default:
		return "Video masih terikat jadwal lama yang lebih lambat dari jadwal tugas."
	}
}

// appendWarning menambahkan peringatan ke pesan taskError, kecuali
// hasil tanpa pesan (batal/shutdown adalah nilai bersama yang tidak
// boleh dimutasi).
func appendWarning(terr *taskError, warning string) {
	if terr == nil || terr.msg == "" {
		return
	}
	terr.msg += " " + warning
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func (w *Worker) installThumbnail(ctx context.Context, task store.Task, channelSrc *tokenSource, drive *googleapi.ShareDownloader) *taskError {
	thumbRef := googleapi.ShareRef{ID: task.DriveThumbnailFileID, ResourceKey: task.DriveThumbnailResourceKey}
	meta, err := driveCall(w, ctx, func(callCtx context.Context) (googleapi.DriveFile, error) {
		return drive.Metadata(callCtx, thumbRef)
	})
	if err != nil {
		return w.classifyMsg(ctx, task, linkNone, err,
			"File thumbnail tidak ditemukan lewat link Google Drive tugas ini. Video sudah terupload terjadwal; perbaiki link/pengaturan berbagi thumbnail lalu ulangi — video tidak diupload ulang.")
	}
	// MIME metadata jalur fallback bisa octet-stream (tidak diketahui):
	// keputusan akhir dari magic bytes hasil unduhan di bawah. MIME
	// yang jelas bukan gambar ditolak sebelum mengunduh.
	switch meta.MimeType {
	case "image/jpeg", "image/png", "image/gif", "application/octet-stream":
	default:
		return failedf("File thumbnail di Drive bukan gambar JPEG/PNG/GIF (tipe %s). Video sudah terupload terjadwal; ganti thumbnail di Drive lalu ulangi — video tidak diupload ulang.", meta.MimeType)
	}
	if meta.Size > maxThumbnailBytes {
		return failedf("Thumbnail di Drive melebihi batas YouTube 2 MB. Video sudah terupload terjadwal; kecilkan thumbnail lalu ulangi — video tidak diupload ulang.")
	}
	if !meta.CanDownload {
		return attentionf("File thumbnail di Drive tidak boleh diunduh lewat link berbaginya. Video sudah terupload terjadwal; minta pemilik mengizinkan unduhan untuk siapa saja yang memiliki link lalu ulangi.")
	}
	type thumbData struct {
		data     []byte
		mimeType string
	}
	thumb, err := driveCall(w, ctx, func(callCtx context.Context) (thumbData, error) {
		data, mimeType, err := drive.DownloadSmall(callCtx, thumbRef, maxThumbnailBytes)
		return thumbData{data: data, mimeType: mimeType}, err
	})
	if err != nil {
		if googleapi.CodeOf(err) == "file_too_large" {
			return failedf("%s Video sudah terupload terjadwal; kecilkan thumbnail lalu ulangi — video tidak diupload ulang.", err.Error())
		}
		return w.classifyMsg(ctx, task, linkNone, err,
			"File thumbnail tidak ditemukan lagi lewat link Google Drive tugas ini. Video sudah terupload terjadwal; perbaiki link/pengaturan berbagi thumbnail lalu ulangi.")
	}
	switch thumb.mimeType {
	case "image/jpeg", "image/png", "image/gif":
	default:
		return failedf("File thumbnail di Drive bukan gambar JPEG/PNG/GIF (tipe %s). Video sudah terupload terjadwal; ganti thumbnail di Drive lalu ulangi — video tidak diupload ulang.", thumb.mimeType)
	}
	_, err = call(ctx, channelSrc, func(callCtx context.Context, token string) (struct{}, error) {
		return struct{}{}, w.google.SetThumbnail(callCtx, token, task.YouTubeVideoID, thumb.mimeType, thumb.data)
	})
	if err != nil {
		if googleapi.IsNotFound(err) {
			return w.resetForReupload(ctx, task)
		}
		terr := w.classify(ctx, task, linkChannel, err)
		if terr.kind == outcomeFailed {
			terr.msg += " Video sudah terupload terjadwal; perbaiki thumbnail lalu ulangi — video tidak diupload ulang."
		}
		return terr
	}
	if err := w.store.MarkThumbnailDone(ctx, task.ID); err != nil {
		return w.classify(ctx, task, linkNone, err)
	}
	return nil
}

// nextQuotaReset adalah tengah malam Pacific berikutnya + 5 menit
// penyangga: kuota harian YouTube API reset di sana, bukan WIB.
func nextQuotaReset(now time.Time) time.Time {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		loc = time.FixedZone("PST", -8*60*60)
	}
	local := now.In(loc)
	next := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 5, 0, 0, loc)
	return next.UTC()
}
