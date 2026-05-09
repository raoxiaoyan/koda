package buildinfo

var (
	Version         = "dev"
	Commit          = ""
	BuildDate       = ""
	Description     = "Kong Plugin Development Workbench"
	RepositoryOwner = "raoxiaoyan"
	RepositoryName  = "koda"
	RepositoryGitURL = "git@github.com:raoxiaoyan/koda.git"
	RepositoryWebURL = "https://github.com/raoxiaoyan/koda"
)

func RepositoryURL() string {
	if RepositoryWebURL != "" {
		return RepositoryWebURL
	}
	return "https://github.com/" + RepositoryOwner + "/" + RepositoryName
}
