package sharedservices

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSharedPassword 用临时文件验证只去除行尾、文件优先及损坏时不回退的处理，不读取本机凭据。
func TestSharedPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	for _, key := range []string{"RULEHUB_DB_PASSWORD", "RULEHUB_REDIS_PASSWORD"} {
		t.Setenv(key, t.Name())
		t.Setenv(key+"_FILE", path)
		value := " " + key + ":@/% "
		if err := os.WriteFile(path, []byte(value+"\r\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := Password(key); err != nil || got != value {
			t.Fatal("secret content was changed or ignored")
		}
		if err := os.WriteFile(path, []byte("\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Password(key); err == nil {
			t.Fatal("empty secret accepted")
		}
		t.Setenv(key+"_FILE", path+".missing")
		if _, err := Password(key); err == nil {
			t.Fatal("missing file must not fall back to an environment secret")
		}
	}
}

// TestRedisOptions 核对主机、容器地址及项目分配的逻辑库，拒绝其他地址、账号、不完整配置和歧义配置。
func TestRedisOptions(t *testing.T) {
	t.Setenv("RULEHUB_REDIS_URL", "")
	t.Setenv("RULEHUB_REDIS_PORT", "6379")
	t.Setenv("RULEHUB_REDIS_USER", "default")
	t.Setenv("RULEHUB_REDIS_DB", "0")
	t.Setenv("RULEHUB_REDIS_PASSWORD_FILE", "")
	t.Setenv("RULEHUB_REDIS_PASSWORD", t.Name())
	for _, host := range []string{"127.0.0.1", "mock-redis"} {
		t.Setenv("RULEHUB_REDIS_HOST", host)
		opts, err := RedisOptions()
		if err != nil || opts == nil || opts.Addr != host+":6379" || opts.DB != 0 || opts.Username != "default" || opts.Password != t.Name() {
			t.Fatal("wrong shared Redis settings")
		}
	}
	for value, want := range map[string]int{"1": 1, "255": 255} {
		t.Setenv("RULEHUB_REDIS_DB", value)
		if opts, err := RedisOptions(); err != nil || opts.DB != want {
			t.Fatal("allocated logical database was ignored", value, err)
		}
	}
	t.Setenv("RULEHUB_REDIS_DB", "0")
	for key, value := range map[string]string{
		"RULEHUB_REDIS_HOST": "redis", "RULEHUB_REDIS_PORT": "65536", "RULEHUB_REDIS_USER": "",
		"RULEHUB_REDIS_DB": "256", "RULEHUB_REDIS_PASSWORD": "", "RULEHUB_REDIS_URL": "redis://mock-redis:6379/0",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			if opts, err := RedisOptions(); err == nil || opts != nil || strings.Contains(err.Error(), "TestRedisOptions") {
				t.Fatal("expected a sanitized configuration error")
			}
		})
	}
}

// TestProjectSchema 验证配置只能指向单个独立 Schema，不允许空值、系统命名空间或路径注入。
func TestProjectSchema(t *testing.T) {
	for _, name := range []string{"", "public", "Public", "pg_catalog", "pg_temp_1", "information_schema", "a,b", "a.b", "a b", "a\"", strings.Repeat("a", 64)} {
		t.Setenv("RULEHUB_DB_SCHEMA", name)
		if _, err := projectSchema(); err == nil {
			t.Fatalf("unsafe schema accepted: %q", name)
		}
	}
	for _, name := range []string{"rulehub", "Project_2", strings.Repeat("a", 63)} {
		t.Setenv("RULEHUB_DB_SCHEMA", name)
		if got, err := projectSchema(); err != nil || got != name {
			t.Fatalf("invalid schema resolution for %q", name)
		}
	}
}
