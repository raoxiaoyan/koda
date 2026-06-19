package versions

const (
	DevelopmentVersionAlias   = "dev"
	DevelopmentEEVersionAlias = "dev-ee"

	DevelopmentOSSRepository = "kong/kong"
	DevelopmentEERepository  = "kong/kong-gateway-dev"
	DevelopmentImageTag      = "master-ubuntu"

	DevelopmentOSSSourceRepo = "kong"
	DevelopmentEESourceRepo  = "kong-ee"
)

// KongVersion represents a single Kong version's full configuration,
// loaded from versions/<version>.yaml
type KongVersion struct {
	Version string `yaml:"version"`

	AssetsVersion string `yaml:"assets_version"`

	Images struct {
		OSS struct {
			Repository string   `yaml:"repository"`
			Tag        string   `yaml:"tag"`
			Platforms  []string `yaml:"platforms"`
		} `yaml:"oss"`
		EE struct {
			Repository string   `yaml:"repository"`
			Tag        string   `yaml:"tag"`
			Platforms  []string `yaml:"platforms"`
		} `yaml:"enterprise"`
		Prebuilt struct {
			Repository string `yaml:"repository"`
			Tag        string `yaml:"tag"`
		} `yaml:"prebuilt"`
	} `yaml:"images"`

	Dependencies struct {
		Postgres struct {
			MinVersion string `yaml:"min_version"`
			Image      string `yaml:"image"`
		} `yaml:"postgres"`
		Cassandra struct {
			MinVersion string `yaml:"min_version"`
			Image      string `yaml:"image"`
		} `yaml:"cassandra"`
		Redis struct {
			Image string `yaml:"image"`
		} `yaml:"redis"`
	} `yaml:"dependencies"`

	Env struct {
		Deprecated []DeprecatedEnv   `yaml:"deprecated"`
		Renamed    []RenamedEnv      `yaml:"renamed"`
		Required   []string          `yaml:"required"`
		Defaults   map[string]string `yaml:"defaults"`
	} `yaml:"env"`

	Features struct {
		Wasm       bool `yaml:"wasm"`
		HybridMode bool `yaml:"hybrid_mode"`
		DBLess     bool `yaml:"dbless"`
		FIPS       bool `yaml:"fips"`
	} `yaml:"features"`

	Migrations struct {
		BootstrapRequired bool     `yaml:"bootstrap_required"`
		BootstrapCmd      []string `yaml:"bootstrap_cmd"`
		UpCmd             []string `yaml:"up_cmd"`
		FinishCmd         []string `yaml:"finish_cmd"`
	} `yaml:"migrations"`

	KnownIssues []KnownIssue `yaml:"known_issues"`
}

type DeprecatedEnv struct {
	Name        string `yaml:"name"`
	Since       string `yaml:"since"`
	Replacement string `yaml:"replacement"`
	Message     string `yaml:"message"`
}

type RenamedEnv struct {
	From  string `yaml:"from"`
	To    string `yaml:"to"`
	Since string `yaml:"since"`
}

type KnownIssue struct {
	ID          string `yaml:"id"`
	Description string `yaml:"description"`
	Workaround  string `yaml:"workaround"`
}

// ImageRef returns the full docker image reference for the given edition.
// edition: "oss" or "ee"
func (kv *KongVersion) ImageRef(edition string) string {
	if edition == "enterprise" {
		return kv.Images.EE.Repository + ":" + kv.Images.EE.Tag
	}
	return kv.Images.OSS.Repository + ":" + kv.Images.OSS.Tag
}

// AssetsRelease returns the release-backed assets version for this KongVersion.
// Development aliases reuse the latest known release helpers as a fallback.
func (kv *KongVersion) AssetsRelease() string {
	if kv.AssetsVersion != "" {
		return kv.AssetsVersion
	}
	return kv.Version
}

// IsDevelopmentAlias reports whether the version spec resolves to a development image alias.
func (kv *KongVersion) IsDevelopmentAlias() bool {
	return kv.Version == DevelopmentVersionAlias || kv.Version == DevelopmentEEVersionAlias
}

// DevelopmentSourceRepo returns the source repository name that holds the dev files.
func (kv *KongVersion) DevelopmentSourceRepo() string {
	if kv.Version == DevelopmentEEVersionAlias {
		return DevelopmentEESourceRepo
	}
	return DevelopmentOSSSourceRepo
}

// HasImageForEdition reports whether this KongVersion defines an image for the requested edition.
func (kv *KongVersion) HasImageForEdition(edition string) bool {
	if edition == "enterprise" {
		return kv.Images.EE.Repository != "" && kv.Images.EE.Tag != ""
	}
	return kv.Images.OSS.Repository != "" && kv.Images.OSS.Tag != ""
}

// PostgresImage returns the postgres docker image for this Kong version.
func (kv *KongVersion) PostgresImage() string {
	if kv.Dependencies.Postgres.Image != "" {
		return kv.Dependencies.Postgres.Image
	}
	return "postgres:13-alpine"
}

// RedisImage returns the redis docker image for this Kong version.
func (kv *KongVersion) RedisImage() string {
	if kv.Dependencies.Redis.Image != "" {
		return kv.Dependencies.Redis.Image
	}
	return "redis:7.0-alpine"
}
