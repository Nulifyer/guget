#!/usr/bin/env bash
# Records docs/demo.gif and docs/screenshot.png from .scripts/demo.tape with
# VHS (https://github.com/charmbracelet/vhs), which needs ttyd and ffmpeg.
#
#   .scripts/demo.sh            build guget, create the demo repository, record
#   .scripts/demo.sh workspace  only create the repository and print its folder
#
# The recording opens one repository, bookshelf/, that mixes four ecosystems:
#
#   src/Bookshelf.Api/          an ASP.NET Core API under central package
#   tests/Bookshelf.Api.Tests/  management, with Swashbuckle pinned on purpose
#   web/                        a React client installed with bun, with
#                               TypeScript held to its minor
#   services/pricing/           a Python service with pinned requirements
#   services/notifier/          a Go worker
#
# Versions are pinned about two years behind on purpose, so the repository
# has updates and advisories to show; the newer versions and the advisories
# come from the live registries at recording time. Creating it needs bun and
# go, which write the lockfiles; the .NET projects are restored when dotnet is
# on PATH.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
work=${GUGET_DEMO_DIR:-${TMPDIR:-/tmp}/guget-demo}
ws=$work/bookshelf

make_dotnet() {
  mkdir -p "$ws/src/Bookshelf.Api" "$ws/tests/Bookshelf.Api.Tests"

  # Only nuget.org, so no source of the person recording is asked or shown.
  cat >"$ws/NuGet.Config" <<'EOF'
<configuration>
  <packageSources>
    <clear />
    <add key="nuget.org" value="https://api.nuget.org/v3/index.json" />
  </packageSources>
</configuration>
EOF

  # Swashbuckle stays on 6.5.0 on purpose: the brackets pin it.
  cat >"$ws/Directory.Packages.props" <<'EOF'
<Project>
  <PropertyGroup>
    <ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>
  </PropertyGroup>
  <ItemGroup>
    <PackageVersion Include="Azure.Identity" Version="1.10.4" />
    <PackageVersion Include="FluentValidation.DependencyInjectionExtensions" Version="11.9.0" />
    <PackageVersion Include="Microsoft.AspNetCore.Authentication.JwtBearer" Version="8.0.2" />
    <PackageVersion Include="Microsoft.EntityFrameworkCore.Sqlite" Version="8.0.2" />
    <PackageVersion Include="Serilog.AspNetCore" Version="8.0.1" />
    <PackageVersion Include="Swashbuckle.AspNetCore" Version="[6.5.0]" />
    <PackageVersion Include="System.Text.Json" Version="8.0.3" />
    <PackageVersion Include="Microsoft.AspNetCore.Mvc.Testing" Version="8.0.2" />
    <PackageVersion Include="Microsoft.NET.Test.Sdk" Version="17.9.0" />
    <PackageVersion Include="NSubstitute" Version="5.1.0" />
    <PackageVersion Include="xunit" Version="2.7.0" />
    <PackageVersion Include="xunit.runner.visualstudio" Version="2.5.7" />
  </ItemGroup>
</Project>
EOF

  cat >"$ws/src/Bookshelf.Api/Bookshelf.Api.csproj" <<'EOF'
<Project Sdk="Microsoft.NET.Sdk.Web">
  <PropertyGroup>
    <TargetFramework>net8.0</TargetFramework>
    <Nullable>enable</Nullable>
    <ImplicitUsings>enable</ImplicitUsings>
  </PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Azure.Identity" />
    <PackageReference Include="FluentValidation.DependencyInjectionExtensions" />
    <PackageReference Include="Microsoft.AspNetCore.Authentication.JwtBearer" />
    <PackageReference Include="Microsoft.EntityFrameworkCore.Sqlite" />
    <PackageReference Include="Serilog.AspNetCore" />
    <PackageReference Include="Swashbuckle.AspNetCore" />
    <PackageReference Include="System.Text.Json" />
  </ItemGroup>
</Project>
EOF
  echo 'var app = WebApplication.CreateBuilder(args).Build();
app.MapGet("/books", () => Array.Empty<string>());
app.Run();' >"$ws/src/Bookshelf.Api/Program.cs"

  cat >"$ws/tests/Bookshelf.Api.Tests/Bookshelf.Api.Tests.csproj" <<'EOF'
<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup>
    <TargetFramework>net8.0</TargetFramework>
    <IsPackable>false</IsPackable>
  </PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Microsoft.AspNetCore.Mvc.Testing" />
    <PackageReference Include="Microsoft.NET.Test.Sdk" />
    <PackageReference Include="NSubstitute" />
    <PackageReference Include="xunit" />
    <PackageReference Include="xunit.runner.visualstudio" />
  </ItemGroup>
  <ItemGroup>
    <ProjectReference Include="..\..\src\Bookshelf.Api\Bookshelf.Api.csproj" />
  </ItemGroup>
</Project>
EOF

  if command -v dotnet >/dev/null; then
    dotnet restore "$ws/tests/Bookshelf.Api.Tests/Bookshelf.Api.Tests.csproj" >/dev/null
  fi
}

make_web() {
  local dir=$ws/web
  mkdir -p "$dir/src"
  # Exact versions while bun writes the lockfile, then the ranges a project
  # installed two years ago declares. TypeScript is held to its minor with ~
  # on purpose.
  write_package() {
    cat >"$dir/package.json" <<EOF
{
  "name": "bookshelf-web",
  "private": true,
  "version": "0.1.0",
  "type": "module",
  "scripts": {
    "dev": "vite",
    "build": "tsc && vite build"
  },
  "dependencies": {
    "@tanstack/react-query": "${1}5.24.1",
    "axios": "${1}1.6.7",
    "react": "${1}18.2.0",
    "react-dom": "${1}18.2.0",
    "react-router-dom": "${1}6.22.1"
  },
  "devDependencies": {
    "@types/react": "${1}18.2.56",
    "@vitejs/plugin-react": "${1}4.2.1",
    "eslint": "${1}8.56.0",
    "typescript": "${2}5.3.3",
    "vite": "${1}5.1.4"
  }
}
EOF
  }
  write_package "" ""
  (cd "$dir" && bun install --lockfile-only --silent)
  write_package "^" "~"
  # The lockfile repeats package.json's specifiers; match them there too.
  sed -E -i 's/^( +"[^"]+": ")([0-9])/\1^\2/; s/"typescript": "\^5\.3\.3"/"typescript": "~5.3.3"/' "$dir/bun.lock"
  echo 'export default function App() { return <h1>Bookshelf</h1> }' >"$dir/src/App.tsx"
}

make_pricing() {
  local dir=$ws/services/pricing
  mkdir -p "$dir/app"

  cat >"$dir/requirements.txt" <<'EOF'
fastapi==0.109.0
uvicorn[standard]==0.27.0
pydantic==2.6.1
sqlalchemy==2.0.25
httpx==0.26.0
jinja2==3.1.2
requests==2.31.0
python-multipart==0.0.6
EOF

  cat >"$dir/requirements-dev.txt" <<'EOF'
-r requirements.txt
pytest==8.0.0
ruff==0.2.1
mypy==1.8.0
EOF
  echo 'from fastapi import FastAPI

app = FastAPI()' >"$dir/app/main.py"
}

make_notifier() {
  local dir=$ws/services/notifier
  mkdir -p "$dir"
  cat >"$dir/main.go" <<'EOF'
package main

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/net/http2"
)

func main() {
	_ = jwt.New(jwt.SigningMethodHS256)
	_ = http2.Server{}
	_ = uuid.New()
	_ = http.ListenAndServe(":8080", chi.NewRouter())
}
EOF
  # Modules whose updates raise one indirect module to different versions
  # overlap in go.mod, and Ctrl+U leaves some of them for a second press.
  # These do not, so one press updates them all.
  cat >"$dir/go.mod" <<'EOF'
module example.com/bookshelf/notifier

go 1.26.0

require (
	github.com/go-chi/chi/v5 v5.0.11
	github.com/golang-jwt/jwt/v5 v5.2.0
	github.com/google/uuid v1.5.0
	golang.org/x/net v0.20.0
)
EOF
  (cd "$dir" && GOTOOLCHAIN=local GOFLAGS=-mod=mod go mod tidy)
}

rm -rf "$ws"
make_dotnet
make_web
make_pricing
make_notifier
# A repository, as the team's would be.
(cd "$ws" && git init -q && git add -A &&
  git -c user.name=demo -c user.email=demo@example.invalid commit -qm "two years ago")
if [[ ${1:-} == workspace ]]; then
  echo "$ws"
  exit 0
fi

for tool in vhs ttyd ffmpeg; do
  command -v "$tool" >/dev/null || { echo "demo.sh: $tool is not on PATH" >&2; exit 1; }
done
mkdir -p "$work/bin"
(cd "$repo/guget" && go build -o "$work/bin/guget" .)
cd "$repo"
GUGET_DEMO_WORKSPACE=$ws PATH="$work/bin:$PATH" vhs .scripts/demo.tape
echo "wrote docs/demo.gif and docs/screenshot.png"
