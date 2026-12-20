package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"starhelm/internal/relay"
)

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func main() {
	addr := flag.String("addr", envOr("RELAY_ADDR", ":8443"), "listen address")
	publicURL := flag.String("public-url", envOr("RELAY_PUBLIC_URL", ""), "public base URL (e.g. https://connect.starhelm.dev)")
	tlsCert := flag.String("tls-cert", envOr("RELAY_TLS_CERT", ""), "optional TLS certificate PEM path")
	tlsKey := flag.String("tls-key", envOr("RELAY_TLS_KEY", ""), "optional TLS private key PEM path")
	apnsKey := flag.String("apns-key", envOr("APNS_KEY_PATH", ""), "optional Apple APNs .p8 key path")
	apnsKeyID := flag.String("apns-key-id", envOr("APNS_KEY_ID", ""), "optional Apple APNs key ID")
	apnsTeamID := flag.String("apns-team-id", envOr("APNS_TEAM_ID", ""), "optional Apple APNs team ID")
	apnsBundle := flag.String("apns-bundle-id", envOr("APNS_BUNDLE_ID", ""), "optional iOS bundle ID")
	apnsSandbox := flag.Bool("apns-sandbox", strings.EqualFold(envOr("APNS_SANDBOX", ""), "true"), "use Apple APNs sandbox endpoint")
	fcmURL := flag.String("fcm-url", envOr("FCM_SERVER_URL", ""), "optional FCM v1 endpoint")
	fcmBearer := flag.String("fcm-bearer", envOr("FCM_BEARER", ""), "optional static FCM bearer token")
	fcmServiceAccount := flag.String("fcm-service-account", envOr("FCM_SERVICE_ACCOUNT_PATH", ""), "optional Firebase service account JSON path for FCM HTTP v1")
	syncDataDir := flag.String("sync-data-dir", envOr("RELAY_SYNC_DATA_DIR", ""), "optional persistent blind mailbox data directory (empty = stateless in-memory)")
	adminEnabled := flag.Bool("admin-enabled", strings.EqualFold(envOr("RELAY_ADMIN_ENABLED", ""), "true") || envOr("RELAY_ADMIN_ENABLED", "") == "1", "enable embedded admin console (/admin)")
	adminUser := flag.String("admin-user", envOr("RELAY_ADMIN_USER", ""), "initial super_admin username on first boot (default admin)")
	adminPassword := flag.String("admin-password", envOr("RELAY_ADMIN_PASSWORD", ""), "optional initial super_admin password on first boot (empty = auto-generate)")
	adminToken := flag.String("admin-token", envOr("RELAY_ADMIN_TOKEN", ""), "optional legacy headless admin API token (also enables admin console)")
	adminAddr := flag.String("admin-addr", envOr("RELAY_ADMIN_ADDR", ""), "optional separate admin listen address (e.g. 127.0.0.1:8081)")
	flag.Parse()

	srv, err := relay.NewServer(relay.ServerConfig{
		PublicBaseURL: *publicURL,
		SyncDataDir:   *syncDataDir,
		AdminEnabled:  *adminEnabled,
		AdminUser:     *adminUser,
		AdminPassword: *adminPassword,
		AdminToken:    *adminToken,
		AdminAddr:     *adminAddr,
		Push: relay.PushConfig{
			APNsKeyPath:           *apnsKey,
			APNsKeyID:             *apnsKeyID,
			APNsTeamID:            *apnsTeamID,
			APNsBundleID:          *apnsBundle,
			APNsSandbox:           *apnsSandbox,
			FCMServerURL:          *fcmURL,
			FCMBearer:             *fcmBearer,
			FCMServiceAccountPath: *fcmServiceAccount,
			FCMServiceAccountJSON: envOr("FCM_SERVICE_ACCOUNT_JSON", ""),
		},
	})
	if err != nil {
		log.Fatalf("starhelm-relay init failed: %v", err)
	}
	defer func() { _ = srv.Close() }()

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	var adminSrv *http.Server
	if srv.AdminEnabled() && strings.TrimSpace(*adminAddr) != "" {
		adminSrv = &http.Server{
			Addr:              strings.TrimSpace(*adminAddr),
			Handler:           srv.AdminHandler(),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
		go func() {
			log.Printf("starhelm-relay admin console listening on %s", adminSrv.Addr)
			if err := adminSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("starhelm-relay admin console error: %v", err)
			}
		}()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shCtx)
		if adminSrv != nil {
			_ = adminSrv.Shutdown(shCtx)
		}
	}()

	log.Printf("starhelm-relay listening on %s (public=%s, sync=%v, admin=%v)", *addr, *publicURL, strings.TrimSpace(*syncDataDir) != "", srv.AdminEnabled())
	if *tlsCert != "" && *tlsKey != "" {
		err = httpSrv.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		err = httpSrv.ListenAndServe()
	}
	if err != nil && err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, "starhelm-relay error:", err)
		os.Exit(1)
	}
}
