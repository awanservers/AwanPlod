// Command awanplod menjalankan server panel AwanPlod.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/awanservers/AwanPlod/internal/config"
	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/store"
	"github.com/awanservers/AwanPlod/internal/web"
	"github.com/awanservers/AwanPlod/internal/worker"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("awanplod: %v", err)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()

	srv, err := web.New(st, cfg.Secret, web.Options{
		TrustProxy:   cfg.TrustProxy,
		PublicOrigin: cfg.PublicOrigin,
	})
	if err != nil {
		return err
	}

	httpServer := srv.HTTPServer(fmt.Sprintf(":%d", cfg.Port))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Cache Laporan dipanaskan di latar agar buka pertama dan ganti
	// channel tidak menunggu panggilan Google.
	srv.StartReportPrewarm(ctx)

	// Worker streaming Drive→YouTube jalan selama server hidup.
	// Klien Google-nya tanpa timeout total (chunk 8 MiB di uplink
	// lambat bisa lama), tetapi dial/TLS/header berbatas waktu;
	// worker sendiri memberi batas per panggilan.
	uploadWorker := worker.New(st, cfg.Secret, &googleapi.Client{
		HTTPClient: &http.Client{
			Transport: &http.Transport{
				DialContext: (&net.Dialer{
					Timeout: 15 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 60 * time.Second,
				ExpectContinueTimeout: 5 * time.Second,
				MaxIdleConnsPerHost:   4,
			},
		},
	}, worker.Options{})
	var workerWG sync.WaitGroup
	workerWG.Add(1)
	go func() {
		defer workerWG.Done()
		uploadWorker.Run(ctx)
	}()

	errCh := make(chan error, 1)
	go func() {
		if cfg.PublicOrigin != "" {
			log.Printf("origin publik dipin ke %s (Redirect URI OAuth %s/oauth/callback)",
				cfg.PublicOrigin, cfg.PublicOrigin)
		}
		log.Printf("AwanPlod mendengarkan di :%d (data: %s)", cfg.Port, cfg.DataDir)
		errCh <- httpServer.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		stop()
		workerWG.Wait()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		log.Printf("mematikan server...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := httpServer.Shutdown(shutdownCtx)
		// Worker berhenti di batas chunk; tugas yang terputus
		// dilanjutkan dari offset tersimpan sesudah restart.
		workerWG.Wait()
		return err
	}
}
