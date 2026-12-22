// Package sharedservices 负责共享服务的凭据读取与连接目标校验，不负责实例生命周期。
package sharedservices

import (
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// Password 优先读取单独挂载的 secret，宿主机直接运行时使用同名环境变量。
// 指定文件后读取失败或内容为空即报错，避免误用旧凭据。仅剥离文件末尾的换行符。
func Password(key string) (string, error) {
	value := os.Getenv(key)
	if path := os.Getenv(key + "_FILE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", errors.New("cannot read secret for " + key)
		}
		value = strings.TrimRight(string(data), "\r\n")
	}
	if value == "" {
		return "", errors.New("missing shared service secret for " + key)
	}
	return value, nil
}

// serviceAddress 从指定服务的环境变量组装单个 TCP 地址，拒绝空地址、端口越界及已停用的内部服务名。
// 不推断其他主机，也不使用驱动的本地默认地址或多主机回退。
func serviceAddress(prefix string) (string, error) {
	host, port := os.Getenv(prefix+"_HOST"), os.Getenv(prefix+"_PORT")
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || host == "" || host == "postgres" || host == "redis" ||
		strings.ContainsAny(host, " ,/@?#\\\t\r\n") || (strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return "", errors.New("invalid external service address for " + prefix)
	}
	return net.JoinHostPort(host, port), nil
}

// RedisOptions 按配置连接现有 Redis，未配置时保留原有的无缓存执行路径。
// 独立运行时允许不配置缓存。保留已指向该实例的旧 URL，禁止两种配置混用或隐式回退。
func RedisOptions() (*redis.Options, error) {
	host, port := os.Getenv("RULEHUB_REDIS_HOST"), os.Getenv("RULEHUB_REDIS_PORT")
	user, db := os.Getenv("RULEHUB_REDIS_USER"), os.Getenv("RULEHUB_REDIS_DB")
	address := strings.TrimSpace(os.Getenv("RULEHUB_REDIS_URL"))
	configured := host != "" || port != "" || user != "" || db != "" ||
		os.Getenv("RULEHUB_REDIS_PASSWORD") != "" || os.Getenv("RULEHUB_REDIS_PASSWORD_FILE") != ""
	var options *redis.Options
	switch {
	case configured:
		target, err := serviceAddress("RULEHUB_REDIS")
		// 每个项目使用已分配的逻辑库，编号限于实例的 0 至 255，缺失或越界时拒绝。
		index, indexErr := strconv.ParseUint(db, 10, 8)
		if err != nil || indexErr != nil || address != "" || user == "" {
			return nil, errors.New("invalid or conflicting shared Redis settings")
		}
		password, err := Password("RULEHUB_REDIS_PASSWORD")
		if err != nil {
			return nil, err
		}
		options = &redis.Options{Network: "tcp", Addr: target, Username: user, Password: password, DB: int(index)}
	case address != "":
		var err error
		options, err = redis.ParseURL(address)
		if err != nil {
			return nil, errors.New("invalid RULEHUB_REDIS_URL")
		}
	default:
		return nil, nil
	}
	if !configured && (options.Network != "tcp" || (options.Addr != "mock-redis:6379" && options.Addr != "127.0.0.1:6379") ||
		options.DB != 0 || (options.Username != "" && options.Username != "default")) {
		return nil, errors.New("only the shared Redis instance and DB 0 are supported")
	}
	// 缓存连接故障时限制阻塞时间，保留应用重新查询和计算的路径。
	options.MaxRetries = -1
	options.DialerRetries = 1
	options.DialTimeout = 500 * time.Millisecond
	options.PoolTimeout = time.Second
	options.ReadTimeout, options.WriteTimeout = time.Second, time.Second
	options.ContextTimeoutEnabled = true
	return options, nil
}
