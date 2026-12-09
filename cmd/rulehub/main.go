package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"rulehub/internal/apiconnection"
	"rulehub/internal/fixtures"
	"rulehub/internal/haieriam"
	"rulehub/internal/platform"
)

func main() {
	if err := run(); err != nil {
		slog.Error("rulehub stopped", "error", err)
		os.Exit(1)
	}
}
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	publicOrigin := strings.TrimSuffix(os.Getenv("RULEHUB_PUBLIC_ORIGIN"), "/")
	if os.Getenv("RULEHUB_LOCAL_MODE") != "1" && publicOrigin == "" {
		return errors.New("configure RULEHUB_PUBLIC_ORIGIN or set RULEHUB_LOCAL_MODE=1 for local use")
	}
	dbURL := os.Getenv("RULEHUB_DATABASE_URL")
	if dbURL == "" {
		return errors.New("RULEHUB_DATABASE_URL is required")
	}
	db, err := pgxpool.New(initCtx, dbURL)
	if err != nil {
		return errors.New("invalid platform database configuration")
	}
	defer db.Close()
	var source platform.SampleSource
	detailsURL, dailyURL := os.Getenv("RULEHUB_TICKET_DETAILS_URL"), os.Getenv("RULEHUB_TICKET_DAILY_URL")
	if detailsURL != "" || dailyURL != "" {
		tickets, err := fixtures.Open(detailsURL, dailyURL)
		if err != nil {
			return err
		}
		source = tickets
	}
	connectionKey, err := localConnectionKey()
	if err != nil {
		return err
	}
	port := os.Getenv("RULEHUB_PORT")
	if port == "" {
		port = "8080"
	}
	iam, err := localHaierIAM(port)
	if err != nil {
		return err
	}
	cache, err := dailyCacheClient()
	if err != nil {
		return err
	}
	defer cache.Close()
	api, err := platform.New(initCtx, db, source, apiconnection.NewTester(publicOrigin == ""), connectionKey, iam, cache)
	if err != nil {
		return err
	}
	if err := api.ConfigureIngress(publicOrigin, os.Getenv("RULEHUB_TRUSTED_PROXIES")); err != nil {
		return err
	}
	if err := api.ConfigureAgentLimits(os.Getenv("RULEHUB_AGENT_REQUESTS_PER_MINUTE"), os.Getenv("RULEHUB_AGENT_MAX_CONCURRENT")); err != nil {
		return err
	}
	if err := api.ConfigureNumberCheck(os.Getenv("RULEHUB_NUMBER_CHECK")); err != nil {
		return err
	}
	if err := api.ConfigureRecompute(os.Getenv("RULEHUB_RECOMPUTE")); err != nil {
		return err
	}
	api.ConfigureIAMAdministrator(os.Getenv("HAIER_IAM_ADMIN_ACCOUNT"))
	if err := api.ConfigureSceneSearch(os.Getenv("RULEHUB_EMBEDDING_URL"), os.Getenv("RULEHUB_EMBEDDING_MODEL"), os.Getenv("RULEHUB_EMBEDDING_API_KEY")); err != nil {
		return err
	}
	piToken, err := localPiToken()
	if err != nil {
		return err
	}
	if err := api.ConfigurePiAgent(os.Getenv("RULEHUB_PI_URL"), piToken); err != nil {
		return err
	}
	internalURL := strings.TrimSpace(os.Getenv("RULEHUB_INTERNAL_URL"))
	if internalURL == "" {
		internalURL = "http://" + net.JoinHostPort("127.0.0.1", port)
	}
	if err := api.ConfigureInternalURL(internalURL); err != nil {
		return err
	}
	polishURL := firstNonEmpty(os.Getenv("RULEHUB_POLISH_MODEL_URL"), os.Getenv("RULEHUB_PI_MODEL_URL"))
	polishModel := firstNonEmpty(os.Getenv("RULEHUB_POLISH_MODEL"), os.Getenv("RULEHUB_PI_MODEL"))
	polishAPIKey, err := resolveModelAPIKey(
		"RULEHUB_POLISH_MODEL_API_KEY", "RULEHUB_POLISH_MODEL_API_KEY_FILE",
		"RULEHUB_PI_MODEL_API_KEY", "RULEHUB_PI_MODEL_API_KEY_FILE",
	)
	if err != nil {
		return err
	}
	if err := api.ConfigureRulePolisher(polishURL, polishModel, polishAPIKey); err != nil {
		return err
	}
	host := os.Getenv("RULEHUB_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	addr := net.JoinHostPort(host, port)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	mux.Handle("/internal/", api)
	mux.Handle("/healthz", api)
	if iam != nil {
		mux.Handle(platform.HaierCallbackPath, api)
	}
	dist := os.Getenv("RULEHUB_FRONTEND_DIST")
	if dist == "" {
		dist = "frontend/dist"
	}
	static := http.FileServer(http.Dir(dist))
	frontend := http.NewServeMux()
	frontend.Handle("/assets/", static)
	frontend.Handle("/favicon.svg", static)
	frontend.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, r, filepath.Join(dist, "index.html"))
	})
	mux.Handle("/", api.FrontendHandler(frontend))
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = server.Shutdown(shutdown)
	}()
	api.StartAgentWorkers(ctx)
	slog.Info("Rule Hub ready", "address", listener.Addr().String())
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// dailyCacheClient connects lazily so an unavailable cache never prevents startup
// or fresh analysis. Bound network waits and leave request retries to normal queries.
func dailyCacheClient() (*redis.Client, error) {
	address := os.Getenv("RULEHUB_REDIS_URL")
	if address == "" {
		address = "redis://127.0.0.1:56379/0"
	}
	options, err := redis.ParseURL(address)
	if err != nil {
		return nil, errors.New("invalid RULEHUB_REDIS_URL")
	}
	options.MaxRetries = -1
	options.DialerRetries = 1
	options.DialTimeout = 500 * time.Millisecond
	options.PoolTimeout = time.Second
	options.ReadTimeout, options.WriteTimeout = time.Second, time.Second
	options.ContextTimeoutEnabled = true
	return redis.NewClient(options), nil
}

func localPiToken() (string, error) {
	token := strings.TrimSpace(os.Getenv("RULEHUB_PI_TOKEN"))
	path := os.Getenv("RULEHUB_PI_TOKEN_FILE")
	if token != "" || path == "" {
		return token, nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 4096 {
		return "", errors.New("RULEHUB_PI_TOKEN_FILE must be a private regular file")
	}
	secret, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(secret)) == "" {
		return "", errors.New("cannot read the Pi Agent service token file")
	}
	return strings.TrimSpace(string(secret)), nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func resolveModelAPIKey(polishEnv, polishFileEnv, piEnv, piFileEnv string) (string, error) {
	for _, pair := range [][2]string{{polishEnv, polishFileEnv}, {piEnv, piFileEnv}} {
		if value := strings.TrimSpace(os.Getenv(pair[0])); value != "" {
			return value, nil
		}
		if path := strings.TrimSpace(os.Getenv(pair[1])); path != "" {
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
				return "", errors.New(pair[1] + " must be a readable regular file")
			}
			secret, err := os.ReadFile(path)
			if err != nil || strings.TrimSpace(string(secret)) == "" {
				return "", errors.New("cannot read " + pair[1])
			}
			return strings.TrimSpace(string(secret)), nil
		}
	}
	return "", nil
}

func localHaierIAM(port string) (*haieriam.Client, error) {
	config := haieriam.Config{
		Host: os.Getenv("HAIER_IAM_HOST"), ClientID: os.Getenv("HAIER_IAM_CLIENT_ID"),
		ClientSecret: os.Getenv("HAIER_IAM_CLIENT_SECRET"), RedirectURI: os.Getenv("HAIER_IAM_REDIRECT_URI"),
		AccountPath: os.Getenv("HAIER_IAM_ACCOUNT_PATH"),
	}
	secretFile := os.Getenv("HAIER_IAM_CLIENT_SECRET_FILE")
	if config.Host == "" && config.ClientID == "" && config.ClientSecret == "" && secretFile == "" {
		return nil, nil
	}
	if config.ClientSecret == "" && secretFile != "" {
		info, err := os.Lstat(secretFile)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 4096 {
			return nil, errors.New("HAIER_IAM_CLIENT_SECRET_FILE must be a private regular file")
		}
		secret, err := os.ReadFile(secretFile)
		if err != nil {
			return nil, errors.New("cannot read the Haier IAM client secret file")
		}
		config.ClientSecret = string(secret)
	}
	if config.AccountPath == "" {
		config.AccountPath = "userName"
	}
	if config.RedirectURI == "" {
		origin := strings.TrimSuffix(os.Getenv("RULEHUB_PUBLIC_ORIGIN"), "/")
		if origin == "" {
			origin = "http://" + net.JoinHostPort("127.0.0.1", port)
		}
		config.RedirectURI = origin + platform.HaierCallbackPath
	}
	callback, err := url.Parse(config.RedirectURI)
	if err != nil || !strings.HasSuffix(callback.Path, platform.HaierCallbackPath) {
		return nil, errors.New("HAIER_IAM_REDIRECT_URI must use the /idp/callback path")
	}
	return haieriam.New(config)
}
