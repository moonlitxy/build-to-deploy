package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"build-to-deploy/internal/sshpool"
	"gopkg.in/yaml.v3"
)

type Config struct {
	mu         sync.RWMutex            `yaml:"-" json:"-"`
	path       string                  `yaml:"-" json:"-"`
	Server     ServerSettings          `yaml:"server" json:"server"`
	SSHServers []*sshpool.ServerConfig `yaml:"sshServers" json:"sshServers"`
	Apps       []*AppConfig            `yaml:"apps" json:"apps"`

	// LatestTagFunc 返回某服务最近一次发布使用的镜像 Tag，用于按服务备份的文件名（服务名_版本号_时间）。
	// 由 main 注入发布记录查询，避免 config 包反向依赖 store。
	LatestTagFunc func(appID string) string `yaml:"-" json:"-"`
}

type ServerSettings struct {
	Listen               string `yaml:"listen" json:"listen"`                             // 默认 ":8080"
	DataDir              string `yaml:"dataDir" json:"dataDir"`                           // 本地缓存、日志存放目录
	YamlBackupDir        string `yaml:"yamlBackupDir" json:"yamlBackupDir"`               // 远程 YAML 修改前备份根目录；内部再按应用 ID 分目录
	YamlBackupKeep       int    `yaml:"yamlBackupKeep" json:"yamlBackupKeep"`             // 每个应用保留的 YAML 备份份数；0 用默认 30，负数表示不按份数清理
	YamlBackupMaxAgeDays int    `yaml:"yamlBackupMaxAgeDays" json:"yamlBackupMaxAgeDays"` // YAML 备份最长保留天数；0 用默认 30，负数表示不按时间清理
	MaxUploadMB          int64  `yaml:"maxUploadMB" json:"maxUploadMB"`                   // 单个上传最大 MB
}

type AppConfig struct {
	ID          string `yaml:"id" json:"id"`
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description" json:"description"`
	ServerID    string `yaml:"serverId" json:"serverId"` // 关联的 SSH 服务器 ID
	Type        string `yaml:"type" json:"type"`         // jar | go | binary

	// 本地编译配置（可选，支持本地一键编译后再通过 VPN 上传产物，也可不编译直接上传）
	LocalProjectDir   string `yaml:"localProjectDir" json:"localProjectDir"`     // 本地项目源码目录，如 /Users/mac/work/order-service
	LocalBuildCmd     string `yaml:"localBuildCmd" json:"localBuildCmd"`         // 本地编译命令，如 mvn clean package -DskipTests
	LocalArtifactPath string `yaml:"localArtifactPath" json:"localArtifactPath"` // 本地编译生成的默认产物路径（可相对 LocalProjectDir），如 target/order-service.jar

	// 目录分离配置（满足需求 2）
	ArtifactDir string `yaml:"artifactDir" json:"artifactDir"` // 产物单独目录，如 /data/artifacts/order-service
	BuildDir    string `yaml:"buildDir" json:"buildDir"`       // 镜像构建单独目录，如 /data/docker-build/order-service
	K8sYamlDir  string `yaml:"k8sYamlDir" json:"k8sYamlDir"`   // K8s YAML 配置目录，如 /data/k8s-yaml
	K8sYamlFile string `yaml:"k8sYamlFile" json:"k8sYamlFile"` // K8s YAML 配置文件名，如 order-service.yaml (支持多个服务共用目录不同文件名)

	// 镜像与部署命令（根据需求 2 灵活配置命令）
	Image          string `yaml:"image" json:"image"`                   // 镜像名称（不含tag）
	BuildCmd       string `yaml:"buildCmd" json:"buildCmd"`             // 构建命令模板
	PushCmd        string `yaml:"pushCmd" json:"pushCmd"`               // 推送命令模板（可选）
	DeployCmd      string `yaml:"deployCmd" json:"deployCmd"`           // 部署命令模板
	Namespace      string `yaml:"namespace" json:"namespace"`           // 默认命名空间
	Deployment     string `yaml:"deployment" json:"deployment"`         // Deployment 名字
	Container      string `yaml:"container" json:"container"`           // 容器名称
	RolloutTimeout int    `yaml:"rolloutTimeout" json:"rolloutTimeout"` // 等待就绪超时（秒）
	AutoRollback   bool   `yaml:"autoRollback" json:"autoRollback"`     // 失败是否自动回滚

	// 部署形态：k8s（默认，走 K8s 滚动发布）或 docker（宿主机上以单个容器运行，不依赖 K8s）
	DeployMode string `yaml:"deployMode" json:"deployMode"`

	// WebDistDir web 类型的解压目录名（相对于 BuildDir），默认 dist。
	// 压缩包原样解压到这里，用户 Dockerfile 用 COPY <WebDistDir> ... 引用。
	WebDistDir string `yaml:"webDistDir" json:"webDistDir"`

	// WebUploadMode 前端产物上传方式：archive（构建后压缩上传，默认）或 dir（目录直传，不压缩）。
	WebUploadMode string `yaml:"webUploadMode" json:"webUploadMode"`
	// WebArchivePath 本地压缩包路径（相对 LocalProjectDir 或绝对路径），仅 archive 模式使用。
	WebArchivePath string `yaml:"webArchivePath" json:"webArchivePath"`
	// WebCompressCmd 本地压缩命令模板，仅 archive 模式使用。
	WebCompressCmd string `yaml:"webCompressCmd" json:"webCompressCmd"`

	// LocalBackup 覆盖服务器同名旧产物 / 改写远程 YAML 前，是否同时在本机保存一份旧文件备份。
	// nil（旧配置未写）视为开启；服务器端的备份始终执行，不受此开关影响。
	LocalBackup *bool `yaml:"localBackup,omitempty" json:"localBackup,omitempty"`

	// Docker 容器部署配置（deployMode=docker 时生效）
	DockerContainer  string `yaml:"dockerContainer" json:"dockerContainer"`   // 容器名，如 shuili-mxpt-manager
	DockerPort       string `yaml:"dockerPort" json:"dockerPort"`             // 端口映射，如 31530:8081
	DockerVolumes    string `yaml:"dockerVolumes" json:"dockerVolumes"`       // 卷映射，逗号分隔宿主机目录:容器目录
	DockerEnv        string `yaml:"dockerEnv" json:"dockerEnv"`               // 环境变量，逗号分隔 KEY=VALUE
	DockerRunOpts    string `yaml:"dockerRunOpts" json:"dockerRunOpts"`       // 其他 docker run 参数，如 --restart=always --network=host
	DockerHealthPath string `yaml:"dockerHealthPath" json:"dockerHealthPath"` // 部署后容器内探测的 HTTP 路径（空则只检查 Running）
}

// DeployModeK8s / DeployModeDocker 两种部署形态
const (
	DeployModeK8s    = "k8s"
	DeployModeDocker = "docker"
)

// TypeWeb 前端静态压缩包类型
const TypeWeb = "web"

// 前端产物上传方式
const (
	WebUploadModeArchive = "archive"
	WebUploadModeDir     = "dir"
)

var (
	// DockerNameRe 容器名：与 docker 的容器名规则一致
	DockerNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	// DockerPortRe 端口映射：仅允许数字端口对，防止把参数拼进 shell
	DockerPortRe = regexp.MustCompile(`^[0-9]{1,5}(:[0-9]{1,5})?$`)
	// DockerSpecRe 卷映射 / 环境变量 / 运行参数：白名单字符
	DockerSpecRe = regexp.MustCompile(`^[A-Za-z0-9._/=:@+,-]*$`)
	// DockerHealthPathRe 健康检查路径
	DockerHealthPathRe = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)
)

// DockerConfigured 是否已配置容器部署所需的容器名
func (a *AppConfig) DockerConfigured() bool {
	return strings.TrimSpace(a.DockerContainer) != ""
}

// ValidateDocker 校验 Docker 部署相关字段：这些值会拼进远程 docker 命令，必须严格白名单
func ValidateDocker(a *AppConfig) error {
	if !DockerNameRe.MatchString(a.DockerContainer) {
		return fmt.Errorf("Docker 容器名不合法，只能包含字母、数字、. _ - (当前: %q)", a.DockerContainer)
	}
	if p := strings.TrimSpace(a.DockerPort); p != "" && !DockerPortRe.MatchString(p) {
		return fmt.Errorf("Docker 端口映射不合法，应形如 31530:8081 (当前: %q)", a.DockerPort)
	}
	if v := strings.TrimSpace(a.DockerVolumes); v != "" && !DockerSpecRe.MatchString(v) {
		return fmt.Errorf("Docker 卷映射不合法，只能使用字母、数字、路径分隔符、冒号与逗号 (当前: %q)", a.DockerVolumes)
	}
	if e := strings.TrimSpace(a.DockerEnv); e != "" && !DockerSpecRe.MatchString(e) {
		return fmt.Errorf("Docker 环境变量不合法，应形如 KEY=VALUE，多个用逗号分隔 (当前: %q)", a.DockerEnv)
	}
	if o := strings.TrimSpace(a.DockerRunOpts); o != "" && !DockerSpecRe.MatchString(o) {
		return fmt.Errorf("Docker 运行参数不合法，只允许字母、数字与 . _ / = : @ + , - (当前: %q)", a.DockerRunOpts)
	}
	if h := strings.TrimSpace(a.DockerHealthPath); h != "" && !DockerHealthPathRe.MatchString(h) {
		return fmt.Errorf("Docker 健康检查路径必须以 / 开头且只包含安全字符 (当前: %q)", a.DockerHealthPath)
	}
	return nil
}

var (
	TagRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	// IDRe 服务器/应用 ID：会出现在日志文件名与前端模板中，限制为安全字符
	IDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// ImageRe 镜像名（不含 Tag）：拒绝空格、分号、$、引号等可进入 shell 的字符
	ImageRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]*$`)
	// RemotePathRe 远程绝对路径：只允许常见安全字符。
	// 同时接受 Windows 盘符路径（C:/...），便于在 Windows 本机测试与本地目录映射场景复用同一套校验。
	RemotePathRe = regexp.MustCompile(`^(/[A-Za-z0-9._~/-]*|[A-Za-z]:/[A-Za-z0-9._~/-]*)$`)
	// WebDistDirRe 前端解压目录：只允许构建目录下的单层目录名
	WebDistDirRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// K8sYamlFileRe K8s YAML 文件名：不得包含目录分隔符或 ..
	K8sYamlFileRe = regexp.MustCompile(`^[A-Za-z0-9._-]+\.ya?ml$`)
	// k8sNameRe K8s 资源名（RFC 1123 label）
	k8sNameRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
)

// ValidateApp 校验会拼入远程 shell 命令或决定远程写入位置的字段，防止命令注入与任意文件写
func ValidateApp(a *AppConfig) error {
	if !IDRe.MatchString(a.ID) {
		return fmt.Errorf("应用 ID 只能包含字母、数字、. _ -，且以字母或数字开头 (当前: %q)", a.ID)
	}
	switch a.Type {
	case "", "jar", "go", "binary", TypeWeb:
	default:
		return fmt.Errorf("产物类型只能是 jar、go、binary 或 web (当前: %q)", a.Type)
	}
	if a.WebDistDir == "." || a.WebDistDir == ".." ||
		(a.WebDistDir != "" && !WebDistDirRe.MatchString(a.WebDistDir)) {
		return fmt.Errorf("前端解压目录只能是构建目录下的单层目录名，只允许字母、数字、. _ - (当前: %q)", a.WebDistDir)
	}
	if a.WebUploadMode != "" && a.WebUploadMode != WebUploadModeArchive && a.WebUploadMode != WebUploadModeDir {
		return fmt.Errorf("前端上传方式只能是 archive（压缩包）或 dir（目录直传） (当前: %q)", a.WebUploadMode)
	}
	if strings.ContainsFunc(a.WebArchivePath, unicode.IsControl) {
		return fmt.Errorf("前端压缩包路径不能包含控制字符")
	}
	if strings.ContainsRune(a.WebCompressCmd, 0) {
		return fmt.Errorf("前端压缩命令不能包含 NUL 字符")
	}
	if a.Namespace != "" && !k8sNameRe.MatchString(a.Namespace) {
		return fmt.Errorf("命名空间不合法 (当前: %q)", a.Namespace)
	}
	if a.Deployment != "" && !k8sNameRe.MatchString(a.Deployment) {
		return fmt.Errorf("Deployment 名称不合法 (当前: %q)", a.Deployment)
	}
	if a.Container != "" && !k8sNameRe.MatchString(a.Container) {
		return fmt.Errorf("容器名称不合法 (当前: %q)", a.Container)
	}
	if strings.TrimSpace(a.Image) != "" && !ImageRe.MatchString(a.Image) {
		return fmt.Errorf("镜像名不合法 (当前: %q)", a.Image)
	}
	for label, p := range map[string]string{"产物目录": a.ArtifactDir, "构建目录": a.BuildDir, "K8s 目录": a.K8sYamlDir} {
		if strings.TrimSpace(p) == "" {
			continue
		}
		// 根目录与 .. 会导致清理或构建命令越界到系统目录，必须拒绝
		if p == "/" {
			return fmt.Errorf("%s不能为根目录 / (当前: %q)", label, p)
		}
		if strings.Contains(p, "..") {
			return fmt.Errorf("%s不能包含 .. (当前: %q)", label, p)
		}
		if !RemotePathRe.MatchString(p) {
			return fmt.Errorf("%s必须是绝对路径且不能包含空格、; $ & | 引号等字符 (当前: %q)", label, p)
		}
	}
	if strings.TrimSpace(a.K8sYamlFile) != "" && !K8sYamlFileRe.MatchString(a.K8sYamlFile) {
		return fmt.Errorf("K8s YAML 文件名不合法，只能是如 order-service.yaml (当前: %q)", a.K8sYamlFile)
	}
	if a.DeployMode != "" && a.DeployMode != DeployModeK8s && a.DeployMode != DeployModeDocker {
		return fmt.Errorf("部署形态只能是 k8s 或 docker (当前: %q)", a.DeployMode)
	}
	if a.DeployMode == DeployModeDocker {
		return ValidateDocker(a)
	}
	// 只填目录、按目录 apply 的模式不会改写镜像版本，发布后线上仍是旧镜像却显示成功。
	// 这里直接拒绝这种配置：要么填具体 YAML 文件名，要么改成 set image 等自管镜像的命令。
	if strings.TrimSpace(a.K8sYamlDir) != "" && strings.TrimSpace(a.K8sYamlFile) == "" {
		cmd := strings.TrimSpace(a.DeployCmd)
		if cmd == "" {
			cmd = "kubectl apply -f {{.K8sYamlDir}}"
		}
		if strings.Contains(cmd, "apply") && strings.Contains(cmd, "{{.K8sYamlDir}}") {
			return fmt.Errorf("仅配置 K8s 目录时无法自动更新镜像版本（apply 目录会部署旧镜像）：请填写 K8s YAML 文件名，或把部署命令改为不依赖目录 apply 的方式")
		}
	}
	return nil
}

func Load(path string) (*Config, error) {
	if err := secureConfigFilePermissions(path); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			cfg := Default()
			cfg.path = path
			_ = cfg.Save()
			return cfg, nil
		}
		return nil, err
	}
	cfg := &Config{}
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	cfg.path = path
	cfg.normalize()
	return cfg, nil
}

func secureConfigFilePermissions(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("配置文件包含 SSH 凭据，当前权限 %04o 过宽且无法收紧为 0600: %w", info.Mode().Perm(), err)
	}
	return nil
}

func Default() *Config {
	return &Config{
		Server: ServerSettings{
			Listen:      "127.0.0.1:8080",
			DataDir:     "./data",
			MaxUploadMB: 2048,
		},
		SSHServers: []*sshpool.ServerConfig{
			{
				ID:       "default-linux",
				Name:     "K8s 构建/部署服务器",
				Host:     "192.168.1.100",
				Port:     22,
				User:     "root",
				AuthType: "password",
				Password: "",
			},
		},
		Apps: []*AppConfig{
			{
				ID:             "order-service",
				Name:           "order-service",
				Description:    "订单服务",
				ServerID:       "default-linux",
				Type:           "jar",
				ArtifactDir:    "/data/packages/order-service",
				BuildDir:       "/data/docker-build/order-service",
				K8sYamlDir:     "/data/k8s-yaml",
				K8sYamlFile:    "order-service.yaml",
				Image:          "harbor.example.com/app/order-service",
				BuildCmd:       "cd {{.BuildDir}} && docker build -t {{.Image}}:{{.Tag}} .",
				PushCmd:        "",
				DeployCmd:      "kubectl apply -f {{.K8sYamlPath}}",
				Namespace:      "prod",
				Deployment:     "order-service",
				Container:      "order-service",
				RolloutTimeout: 300,
				AutoRollback:   true,
			},
		},
	}
}

func (c *Config) normalize() {
	if c.Server.Listen == "" {
		// 默认只监听本机回环地址：服务无认证，不应暴露到局域网
		c.Server.Listen = "127.0.0.1:8080"
	}
	if c.Server.DataDir == "" {
		c.Server.DataDir = "./data"
	}
	if c.Server.YamlBackupDir == "" {
		c.Server.YamlBackupDir = filepath.Join(c.Server.DataDir, "yaml-backups")
	}
	if c.Server.YamlBackupKeep == 0 {
		c.Server.YamlBackupKeep = 30
	}
	if c.Server.YamlBackupMaxAgeDays == 0 {
		c.Server.YamlBackupMaxAgeDays = 30
	}
	if c.Server.MaxUploadMB <= 0 {
		c.Server.MaxUploadMB = 2048
	}
	// 上限 1 PB：再大就会在 <<20 换算字节时溢出为负数，使上传大小校验失效
	if c.Server.MaxUploadMB > 1<<30 {
		c.Server.MaxUploadMB = 1 << 30
	}

	for _, app := range c.Apps {
		normalizeApp(app)
	}
}

// normalizeApp 补齐单个应用的默认值（配置加载与按服务恢复备份共用同一规则）
func normalizeApp(app *AppConfig) {
	if app == nil {
		return
	}
	// 空 type 保持原样：旧配置未写 type 时，产物名沿用 templates.ArtifactName("") 的 "app"，
	// 若在这里补成 "jar" 会改为 "app.jar"，静默破坏用户 Dockerfile 的 COPY app。
	if app.Type == TypeWeb && strings.TrimSpace(app.WebDistDir) == "" {
		app.WebDistDir = "dist"
	}
	if app.Type == TypeWeb && strings.TrimSpace(app.WebUploadMode) == "" {
		app.WebUploadMode = WebUploadModeArchive
	}
	if app.ID == "" {
		app.ID = app.Name
	}
	if app.DeployMode == "" {
		app.DeployMode = DeployModeK8s
	}
	if app.DeployMode == DeployModeDocker && app.DockerContainer == "" {
		// 容器名默认与 Deployment 同名，兼容"同一应用两种形态切换"
		app.DockerContainer = app.Deployment
		if app.DockerContainer == "" {
			app.DockerContainer = app.Name
		}
	}
	if app.BuildCmd == "" {
		app.BuildCmd = "cd {{.BuildDir}} && docker build -t {{.Image}}:{{.Tag}} ."
	}
	if app.DeployCmd == "" && app.DeployMode == DeployModeDocker {
		// Docker 形态不依赖 K8s YAML：由流水线直接 docker rm/run 容器
		app.DeployCmd = "docker run -d --name {{.Container}} {{.Image}}:{{.Tag}}"
	}
	if app.DeployCmd == "" {
		if app.K8sYamlFile != "" {
			app.DeployCmd = "kubectl apply -f {{.K8sYamlPath}}"
		} else if app.K8sYamlDir != "" {
			app.DeployCmd = "kubectl apply -f {{.K8sYamlDir}}"
		} else {
			app.DeployCmd = "kubectl -n {{.Namespace}} set image deployment/{{.Deployment}} {{.Container}}={{.Image}}:{{.Tag}}"
		}
	}
	if app.Namespace == "" {
		app.Namespace = "default"
	}
	if app.Deployment == "" {
		app.Deployment = app.Name
	}
	if app.Container == "" {
		app.Container = app.Deployment
	}
	if app.RolloutTimeout <= 0 {
		app.RolloutTimeout = 300
	}
	// 规范化路径统一为 linux 斜杠（保留根路径 "/"，避免 "cp -f x /" 之类命令被改写）
	app.ArtifactDir = trimRemoteSlash(app.ArtifactDir)
	app.BuildDir = trimRemoteSlash(app.BuildDir)
	app.K8sYamlDir = trimRemoteSlash(app.K8sYamlDir)
	// YAML 文件名只允许纯文件名（拒绝 ../ 目录穿越）
	if app.K8sYamlFile != "" && strings.ContainsAny(app.K8sYamlFile, "/\\") {
		app.K8sYamlFile = filepath.Base(app.K8sYamlFile)
	}
}

func trimRemoteSlash(p string) string {
	p = filepath.ToSlash(p)
	if p == "/" {
		return p
	}
	return strings.TrimRight(p, "/")
}

func (c *Config) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saveUnlocked()
}

// FindApp 返回应用的副本：配置可在网页上随时被替换，直接返回内部指针会让调用方读到半更新数据
func (c *Config) FindApp(idOrName string) *AppConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, a := range c.Apps {
		if a.ID == idOrName || a.Name == idOrName {
			cp := *a
			return &cp
		}
	}
	return nil
}

// FindServer 按 ID 精确查找服务器配置，找不到返回 nil。
// 禁止兜底返回第一台：调用方会据此操作远程主机，兜底会静默连错机器
func (c *Config) FindServer(id string) *sshpool.ServerConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, s := range c.SSHServers {
		if s.ID == id {
			cp := *s
			return &cp
		}
	}
	return nil
}

// ListServers 返回服务器配置的快照，供 API 层序列化
func (c *Config) ListServers() []*sshpool.ServerConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]*sshpool.ServerConfig, 0, len(c.SSHServers))
	for _, s := range c.SSHServers {
		cp := *s
		out = append(out, &cp)
	}
	return out
}

// ListApps 返回应用配置的快照，供 API 层序列化
func (c *Config) ListApps() []*AppConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]*AppConfig, 0, len(c.Apps))
	for _, a := range c.Apps {
		cp := *a
		out = append(out, &cp)
	}
	return out
}

// ServerSettingsSnapshot 返回 server 段配置的只读快照
func (c *Config) ServerSettingsSnapshot() ServerSettings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Server
}

func (c *Config) UpdateServer(s *sshpool.ServerConfig) error {
	if s == nil || !IDRe.MatchString(s.ID) {
		return fmt.Errorf("服务器 ID 不合法，只能包含字母、数字、. _ -")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	found := false
	for i, old := range c.SSHServers {
		if old.ID == s.ID {
			cp := *s
			c.SSHServers[i] = &cp
			found = true
			break
		}
	}
	if !found {
		cp := *s
		c.SSHServers = append(c.SSHServers, &cp)
	}
	return c.saveUnlocked()
}

func (c *Config) DeleteServer(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var updated []*sshpool.ServerConfig
	for _, s := range c.SSHServers {
		if s.ID != id {
			updated = append(updated, s)
		}
	}
	c.SSHServers = updated
	return c.saveUnlocked()
}

func (c *Config) UpdateApp(app *AppConfig) error {
	if app == nil {
		return fmt.Errorf("应用配置不能为空")
	}
	if err := ValidateApp(app); err != nil {
		return err
	}
	if !IDRe.MatchString(app.Name) {
		return fmt.Errorf("应用名称会同时用作应用 ID，只能包含字母、数字、. _ -，且以字母或数字开头 (当前: %q)", app.Name)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	found := false
	for i, old := range c.Apps {
		if old.ID == app.ID {
			// 保存前把该服务的旧配置存档：文件名带服务名与最近一次发布的版本号，可单独回滚该服务
			c.backupAppLocked(old)
			cp := *app
			c.Apps[i] = &cp
			found = true
			break
		}
	}
	if !found {
		cp := *app
		c.Apps = append(c.Apps, &cp)
	}
	return c.saveUnlocked()
}

// UpdateLocalArtifactPath 只更新某个应用的本地产物路径（发布时用户临时选择新文件）。
// 加锁顺序必须与 Save 一致：先 c.mu 再走导出，否则与保存并发时会死锁。
func (c *Config) UpdateLocalArtifactPath(appID, path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, a := range c.Apps {
		if a.ID == appID || a.Name == appID {
			cp := *a
			cp.LocalArtifactPath = path
			if err := ValidateApp(&cp); err != nil {
				return err
			}
			c.Apps[i] = &cp
			return c.saveUnlocked()
		}
	}
	return fmt.Errorf("应用 %s 不存在", appID)
}

func (c *Config) DeleteApp(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var updated []*AppConfig
	for _, a := range c.Apps {
		if a.ID != id {
			updated = append(updated, a)
		} else {
			// 删除前留档：误删后可按服务恢复
			c.backupAppLocked(a)
		}
	}
	c.Apps = updated
	return c.saveUnlocked()
}

func (c *Config) saveUnlocked() error {
	b, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	if c.path == "" {
		c.path = "configs/config.yaml"
	}
	// 写入前备份上一版：配置页每次保存都留档，改错可一键恢复。
	// 备份失败（磁盘满、目录只读）不能让保存本身失败，否则用户无法修改配置
	if _, statErr := os.Stat(c.path); statErr == nil {
		_ = c.backupLocked()
	}
	// 原子写入：避免进程中断留下截断的配置文件；权限收紧到 0600（含 SSH 明文密码）
	if dir := filepath.Dir(c.path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

// maxConfigBackups 配置备份保留份数
const maxConfigBackups = 20

// backupNameRe 备份文件名格式：恢复时严格校验，防止路径穿越
var backupNameRe = regexp.MustCompile(`^\d{8}-\d{6}\.\d+\.ya?ml$`)

// ConfigBackup 备份文件信息
type ConfigBackup struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func (c *Config) backupDir() string {
	return filepath.Join(filepath.Dir(c.path), ".backups")
}

// backupEntries 返回备份目录中的合法备份文件（按字典序，即时间序）。目录不存在时返回 nil。
func (c *Config) backupEntries() ([]os.DirEntry, error) {
	entries, err := os.ReadDir(c.backupDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []os.DirEntry
	for _, e := range entries {
		if !e.IsDir() && backupNameRe.MatchString(e.Name()) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out, nil
}

// backupLocked 复制当前配置文件到备份目录，仅保留最近份
func (c *Config) backupLocked() error {
	dir := c.backupDir()
	// 备份含 SSH 明文密码：目录收紧到 0700，文件 0600
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := os.ReadFile(c.path)
	if err != nil {
		return err
	}
	name := time.Now().Format("20060102-150405.000000000") + ".yaml"
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		return err
	}
	entries, err := c.backupEntries()
	if err != nil {
		return err
	}
	// 文件名即时间戳，字典序即时间序，删掉最旧的
	for _, old := range entries[:max(0, len(entries)-maxConfigBackups)] {
		_ = os.Remove(filepath.Join(dir, old.Name()))
	}
	return nil
}

// Backups 列出可恢复的配置备份（按时间倒序）
func (c *Config) Backups() ([]ConfigBackup, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entries, err := c.backupEntries()
	if err != nil {
		return nil, err
	}
	out := make([]ConfigBackup, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		var size int64
		if info, err := entries[i].Info(); err == nil {
			size = info.Size()
		}
		out = append(out, ConfigBackup{Name: entries[i].Name(), Size: size})
	}
	return out, nil
}

// Restore 恢复指定备份：先备份当前版本，再用备份覆盖并重载，支持反复回滚
func (c *Config) Restore(name string) error {
	if !backupNameRe.MatchString(name) {
		return fmt.Errorf("备份名称不合法: %q", name)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// 恢复前同样尽量备份当前版本，备份失败不阻断恢复
	_ = c.backupLocked()
	b, err := os.ReadFile(filepath.Join(c.backupDir(), name))
	if err != nil {
		return fmt.Errorf("读取备份失败: %w", err)
	}
	fresh := &Config{}
	if err := yaml.Unmarshal(b, fresh); err != nil {
		return fmt.Errorf("备份文件损坏: %w", err)
	}
	fresh.path = c.path
	fresh.normalize()
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.path); err != nil {
		return err
	}
	c.Server = fresh.Server
	c.SSHServers = fresh.SSHServers
	c.Apps = fresh.Apps
	return nil
}

// ---------- 按服务的配置备份与恢复 ----------
//
// 整份配置的备份（上面）不知道变更属于哪个服务；这里额外把每次应用配置变更存档到
// .backups/apps/，文件名包含服务名、最近一次发布版本号与时间，恢复时只替换该服务。

// AppBackup 单个服务的配置备份信息
type AppBackup struct {
	Name      string    `json:"name"` // 备份文件名（恢复时回传）
	AppID     string    `json:"appId"`
	AppName   string    `json:"appName"`
	Image     string    `json:"image"`
	Tag       string    `json:"tag"` // 备份时该服务最近一次发布的版本号，未发布过为 no-tag
	ServerID  string    `json:"serverId,omitempty"`
	YamlPath  string    `json:"yamlPath,omitempty"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"createdAt"`
}

// appBackupFile 备份文件内容：元信息 + 该服务当时的完整配置
type appBackupFile struct {
	AppID     string     `yaml:"appId"`
	AppName   string     `yaml:"appName"`
	Image     string     `yaml:"image"`
	Tag       string     `yaml:"tag"`
	ServerID  string     `yaml:"serverId,omitempty"`
	YamlPath  string     `yaml:"yamlPath,omitempty"`
	CreatedAt time.Time  `yaml:"createdAt"`
	App       *AppConfig `yaml:"app"`
}

// maxAppBackupsPerApp 每个服务保留的配置备份份数
const maxAppBackupsPerApp = 20

func (c *Config) appBackupDir() string {
	return filepath.Join(c.backupDir(), "apps")
}

// sanitizeBackupPart 备份文件名片段：只允许字母、数字、. _ -，其余替换为 -
func sanitizeBackupPart(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-")
	if out == "" {
		return "no-tag"
	}
	return out
}

// backupAppLocked 把某个服务的当前配置存档；失败不阻断保存（磁盘满/目录只读时仍应允许改配置）
func (c *Config) backupAppLocked(app *AppConfig) {
	if app == nil || app.ID == "" {
		return
	}
	dir := c.appBackupDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tag := ""
	if c.LatestTagFunc != nil {
		tag = c.LatestTagFunc(app.ID)
	}
	tag = sanitizeBackupPart(tag)
	now := time.Now()
	payload := appBackupFile{
		AppID:     app.ID,
		AppName:   app.Name,
		Image:     app.Image,
		Tag:       tag,
		ServerID:  app.ServerID,
		YamlPath:  app.K8sYamlFile,
		CreatedAt: now,
		App:       app,
	}
	b, err := yaml.Marshal(payload)
	if err != nil {
		return
	}
	name := fmt.Sprintf("%s_%s_%s.yaml", sanitizeBackupPart(app.ID), tag, now.Format("20060102-150405.000000000"))
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		return
	}
	// 只保留该服务最近的 N 份：按文件名里的时间戳排序（字典序即时间序）
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	prefix := sanitizeBackupPart(app.ID) + "_"
	var mine []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		mine = append(mine, e.Name())
	}
	sort.Strings(mine)
	for _, oldName := range mine[:max(0, len(mine)-maxAppBackupsPerApp)] {
		_ = os.Remove(filepath.Join(dir, oldName))
	}
}

// AppBackups 列出可按服务恢复的配置备份（按时间倒序）
func (c *Config) AppBackups() ([]AppBackup, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entries, err := os.ReadDir(c.appBackupDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]AppBackup, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(c.appBackupDir(), e.Name()))
		if err != nil {
			continue
		}
		var payload appBackupFile
		if err := yaml.Unmarshal(b, &payload); err != nil || payload.App == nil {
			continue
		}
		var size int64
		if info, err := e.Info(); err == nil {
			size = info.Size()
		}
		out = append(out, AppBackup{
			Name:      e.Name(),
			AppID:     payload.AppID,
			AppName:   payload.AppName,
			Image:     payload.Image,
			Tag:       payload.Tag,
			ServerID:  payload.ServerID,
			YamlPath:  payload.YamlPath,
			Size:      size,
			CreatedAt: payload.CreatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].Name > out[j].Name
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

// AppBackupDiff 返回当前应用配置与指定备份内容的 YAML 文本，供恢复前预览差异。
func (c *Config) AppBackupDiff(name string) (string, string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	path, err := c.findAppBackupPath(name)
	if err != nil {
		return "", "", err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("读取备份失败: %w", err)
	}
	var payload appBackupFile
	if err := yaml.Unmarshal(b, &payload); err != nil {
		return "", "", fmt.Errorf("备份文件损坏: %w", err)
	}
	if payload.App == nil || payload.App.ID == "" {
		return "", "", fmt.Errorf("备份文件缺少应用配置")
	}
	backupApp := *payload.App
	normalizeApp(&backupApp)
	after, err := yaml.Marshal(&backupApp)
	if err != nil {
		return "", "", err
	}
	var current *AppConfig
	for _, app := range c.Apps {
		if app.ID == backupApp.ID {
			cp := *app
			current = &cp
			break
		}
	}
	var before []byte
	if current != nil {
		before, err = yaml.Marshal(current)
		if err != nil {
			return "", "", err
		}
	}
	return string(before), string(after), nil
}

// findAppBackupPath 在备份目录中按文件名精确查找，避免用户传入路径穿越
func (c *Config) findAppBackupPath(name string) (string, error) {
	if name == "" || name != filepath.Base(name) || !strings.HasSuffix(name, ".yaml") {
		return "", fmt.Errorf("备份名称不合法: %q", name)
	}
	entries, err := os.ReadDir(c.appBackupDir())
	if err != nil {
		return "", fmt.Errorf("读取备份目录失败: %w", err)
	}
	for _, e := range entries {
		if !e.IsDir() && e.Name() == name {
			return filepath.Join(c.appBackupDir(), name), nil
		}
	}
	return "", fmt.Errorf("备份不存在: %s", name)
}

// RestoreApp 只恢复某个服务的配置：恢复前把当前版本再存档一次，可反复回滚
func (c *Config) RestoreApp(name string) (*AppConfig, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, err := c.findAppBackupPath(name)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("读取备份失败: %w", err)
	}
	var payload appBackupFile
	if err := yaml.Unmarshal(b, &payload); err != nil {
		return nil, fmt.Errorf("备份文件损坏: %w", err)
	}
	if payload.App == nil || payload.App.ID == "" {
		return nil, fmt.Errorf("备份文件缺少应用配置")
	}
	cp := *payload.App
	normalizeApp(&cp)

	replaced := false
	for i, old := range c.Apps {
		if old.ID == cp.ID {
			c.backupAppLocked(old)
			c.Apps[i] = &cp
			replaced = true
			break
		}
	}
	if !replaced {
		// 服务已被删除：恢复等同于重新添加回来
		c.Apps = append(c.Apps, &cp)
	}
	if err := c.saveUnlocked(); err != nil {
		return nil, err
	}
	return &cp, nil
}

// ExpandHome 展开开头的 ~ 为当前用户主目录
func ExpandHome(p string) string { return expandHome(p) }

func expandHome(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// WithOverrides 返回应用配置副本，并用前端尚未保存的编辑值覆盖构建相关字段（仅用于发布前本地比对，不落盘）
func (a *AppConfig) WithOverrides(buildDir, buildCmd string) *AppConfig {
	cp := *a
	if d := strings.TrimSpace(buildDir); d != "" {
		cp.BuildDir = trimRemoteSlash(d)
	}
	if c := strings.TrimSpace(buildCmd); c != "" {
		cp.BuildCmd = c
	}
	return &cp
}

// WebDistDirOrDefault 返回前端解压目录；未配置时使用 dist。
func (a *AppConfig) WebDistDirOrDefault() string {
	if a == nil || strings.TrimSpace(a.WebDistDir) == "" {
		return "dist"
	}
	return a.WebDistDir
}

// WebUploadModeOrDefault 返回前端产物上传方式；未配置时保持旧行为：压缩包上传。
func (a *AppConfig) WebUploadModeOrDefault() string {
	if a == nil || strings.TrimSpace(a.WebUploadMode) == "" {
		return WebUploadModeArchive
	}
	return strings.TrimSpace(a.WebUploadMode)
}

// LocalBackupEnabled 返回是否同时在本地保存旧文件备份；未配置时默认开启。
func (a *AppConfig) LocalBackupEnabled() bool {
	return a == nil || a.LocalBackup == nil || *a.LocalBackup
}

// ResolveLocalProjectDir 返回展开 ~ 后的本地项目目录路径
func (a *AppConfig) ResolveLocalProjectDir() string {
	return expandHome(a.LocalProjectDir)
}

// ResolveLocalArtifactPath 返回展开 ~ 且结合 LocalProjectDir 解析后的本地默认产物绝对路径
func (a *AppConfig) ResolveLocalArtifactPath() string {
	p := expandHome(a.LocalArtifactPath)
	if p == "" {
		return ""
	}
	// 先展开 ~ 再判断绝对路径，避免 "~/x" 被当成相对路径拼到项目目录下
	if !filepath.IsAbs(p) && strings.TrimSpace(a.LocalProjectDir) != "" {
		return filepath.Join(a.ResolveLocalProjectDir(), p)
	}
	return p
}
