#!/usr/bin/env sh

set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

# shellcheck disable=SC1091
. "$script_dir/.koda.env"

version="${KODA_VERSION:-$KODA_DEFAULT_VERSION}"
commit=$(git -C "$script_dir" rev-parse --short HEAD 2>/dev/null || true)
build_date=$(date -u +"%Y-%m-%dT%H:%M:%SZ")
description="${KODA_DESCRIPTION:-Kong Plugin Development Workbench}"
repository_web_url="${KODA_REPOSITORY_WEB_URL:-https://github.com/$KODA_REPOSITORY_OWNER/$KODA_REPOSITORY_NAME}"
repository_git_url="${KODA_REPOSITORY_GIT_URL:-git@github.com:$KODA_REPOSITORY_OWNER/$KODA_REPOSITORY_NAME.git}"
ldflags="-X github.com/kong/koda/internal/buildinfo.Version=$version -X github.com/kong/koda/internal/buildinfo.Commit=$commit -X github.com/kong/koda/internal/buildinfo.BuildDate=$build_date -X 'github.com/kong/koda/internal/buildinfo.Description=$description' -X github.com/kong/koda/internal/buildinfo.RepositoryOwner=$KODA_REPOSITORY_OWNER -X github.com/kong/koda/internal/buildinfo.RepositoryName=$KODA_REPOSITORY_NAME -X github.com/kong/koda/internal/buildinfo.RepositoryGitURL=$repository_git_url -X github.com/kong/koda/internal/buildinfo.RepositoryWebURL=$repository_web_url"

cd "$script_dir"

go mod tidy
go build -buildvcs=false -ldflags "$ldflags" -o koda ./cmd/koda