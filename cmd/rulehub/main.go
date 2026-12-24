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

	"github.com/redis/go-redis/v9"

	"rulehub/internal/apiconnection"
	"rulehub/internal/haieriam"
	"rulehub/internal/platform"
	"rulehub/internal/sharedservices"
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
	initCtx, cancel := context.WithTimeout(ctx, startupLimit)
	defer cancel()
	publicOrigin := strings.TrimSuffix(os.Getenv("RULEHUB_PUBLIC_ORIGIN"), "/")
	if os.Getenv("RULEHUB_LOCAL_MODE") != "1" && publicOrigin == "" {
		return errors.New("configure RULEHUB_PUBLIC_ORIGIN or set RULEHUB_LOCAL_MODE=1 for local use")
	}
	db, err := sharedservices.OpenPostgres(initCtx)
	if err != nil {
		return err
	}
	defer db.Close()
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
	if cache != nil {
		defer cache.Close()
	}
	httpConnector, err := apiconnection.NewRestrictedTester(os.Getenv("RULEHUB_LOCAL_MODE") == "1", os.Getenv("RULEHUB_HTTP_API_BASES"))
	if err != nil {
		return err
	}
	api, err := platform.New(initCtx, db, httpConnector, connectionKey, iam, cache)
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
	if err := api.ConfigureProcessingPlan(os.Getenv("RULEHUB_PROCESSING_PLAN")); err != nil {
		return err
	}
	if err := api.ConfigureRecompute(os.Getenv("RULEHUB_RECOMPUTE")); err != nil {
		return err
	}
	api.ConfigureIAMAdministrator(os.Getenv("HAIER_IAM_ADMIN_ACCOUNT"))
	// 平台库没有 vector 扩展时不启用向量检索，分析单元与算子改用关键词，避免每次检索都计算无处保存的向量。
	vectors, err := sharedservices.VectorAvailable(initCtx, db)
	if err != nil {
		return errors.New("cannot check the vector extension of the platform database")
	}
	if !vectors {
		slog.Warn("vector extension not installed; scene and operator search use keywords only")
	} else if err := api.ConfigureSceneSearch(os.Getenv("RULEHUB_EMBEDDING_URL"), os.Getenv("RULEHUB_EMBEDDING_MODEL"), os.Getenv("RULEHUB_EMBEDDING_API_KEY")); err != nil {
		return err
	}
	// DeerFlow 智能体服务：dataset-draft 与全部 MCP 技能（rule-configuration、analysis-topic、
	// recompute、arbitration）经由它执行；地址为空时这些功能报告未启用。
	agentToken, err := serviceToken("RULEHUB_AGENT_TOKEN", "RULEHUB_AGENT_TOKEN_FILE")
	if err != nil {
		return err
	}
	if err := api.ConfigureAgent(os.Getenv("RULEHUB_AGENT_URL"), agentToken); err != nil {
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
	// 算子向量检索只需填写模型名称，地址与密钥默认沿用共用模型网关。
	operatorKey, err := resolveModelAPIKey(
		"RULEHUB_OPERATOR_EMBEDDING_API_KEY", "RULEHUB_OPERATOR_EMBEDDING_API_KEY_FILE",
		"RULEHUB_PI_MODEL_API_KEY", "RULEHUB_PI_MODEL_API_KEY_FILE",
	)
	if err != nil {
		return err
	}
	operatorURL := firstNonEmpty(os.Getenv("RULEHUB_OPERATOR_EMBEDDING_URL"), strings.TrimSuffix(strings.TrimSuffix(os.Getenv("RULEHUB_PI_MODEL_URL"), "/"), "/chat/completions")+"/embeddings")
	if vectors {
		if err := api.ConfigureOperatorSearch(operatorURL, os.Getenv("RULEHUB_OPERATOR_EMBEDDING_MODEL"), operatorKey); err != nil {
			return err
		}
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
	// 收到停止信号后先等进行中的智能体任务结束，期间照常处理其他请求；监听保持开启，智能体才能回调平台。
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		drain, stop := context.WithTimeout(context.Background(), drainLimit)
		defer stop()
		api.Drain(drain)
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = server.Shutdown(shutdown)
	}()
	api.StartAgentWorkers(ctx)
	slog.Info("Rule Hub ready", "address", listener.Addr().String())
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		// Serve 在开始关闭时就返回，须等响应写完再退出进程。
		<-stopped
		return nil
	}
	return err
}

// startupLimit 是启动初始化（连接校验与全部迁移）的总时限。迁移需要数十次数据库往返，
// 平台库在远端且单次往返可达 0.5 秒以上时，15 秒不足以完成。
const startupLimit = 60 * time.Second

// drainLimit 是停止前等待智能体任务的最长时间，须短于 compose.yaml 中的 stop_grace_period。
const drainLimit = 220 * time.Second

// dailyCacheClient 仅在验证共享服务配置后创建客户端。首次缓存操作时才建立连接。
func dailyCacheClient() (*redis.Client, error) {
	options, err := sharedservices.RedisOptions()
	if err != nil || options == nil {
		return nil, err
	}
	return redis.NewClient(options), nil
}

// serviceToken 读取内部智能体服务的共享令牌：环境变量优先，否则读取权限仅限本用户的令牌文件。
func serviceToken(tokenEnv, fileEnv string) (string, error) {
	token := strings.TrimSpace(os.Getenv(tokenEnv))
	path := os.Getenv(fileEnv)
	if token != "" || path == "" {
		return token, nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 4096 {
		return "", errors.New(fileEnv + " must be a private regular file")
	}
	secret, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(secret)) == "" {
		return "", errors.New("cannot read the agent service token file " + fileEnv)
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
