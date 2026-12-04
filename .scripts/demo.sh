#!/usr/bin/env bash
# Records docs/demo.gif and docs/screenshot.png from .scripts/demo.tape with
# VHS (https://github.com/charmbracelet/vhs), which needs ttyd and ffmpeg.
#
#   .scripts/demo.sh            build guget, create the demo projects, record
#   .scripts/demo.sh workspace  only create the projects and print their folder
#
# The recording visits three small projects, one after another:
#
#   bookshelf/  an ASP.NET Core API with tests under central package
#               management, and a React client built with Vite (npm)
#   pricing/    a Python FastAPI service with pinned requirements
#   edge-api/   a Bun API on Hono
#
# Versions are pinned about two years behind on purpose, so each project has
# updates and advisories to show; the newer versions and the advisories come
# from the live registries at recording time. Creating edge-api needs bun,
# which writes its lockfile; the .NET projects are restored when dotnet is on
# PATH.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
work=${GUGET_DEMO_DIR:-${TMPDIR:-/tmp}/guget-demo}
projects=$work/projects

make_bookshelf() {
  local ws=$projects/bookshelf
  mkdir -p "$ws/src/Bookshelf.Api" "$ws/tests/Bookshelf.Api.Tests" "$ws/src/client/src"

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
    <PackageVersion Include="Swashbuckle.AspNetCore" Version="6.5.0" />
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

  cat >"$ws/src/client/package.json" <<'EOF'
{
  "name": "bookshelf-client",
  "private": true,
  "version": "0.1.0",
  "type": "module",
  "scripts": {
    "dev": "vite",
    "build": "tsc && vite build"
  },
  "dependencies": {
    "@tanstack/react-query": "^5.24.1",
    "axios": "^1.6.7",
    "react": "^18.2.0",
    "react-dom": "^18.2.0",
    "react-router-dom": "^6.22.1"
  },
  "devDependencies": {
    "@types/react": "^18.2.56",
    "@vitejs/plugin-react": "^4.2.1",
    "eslint": "^8.56.0",
    "typescript": "^5.3.3",
    "vite": "^5.1.4"
  }
}
EOF
  echo 'export default function App() { return <h1>Bookshelf</h1> }' >"$ws/src/client/src/App.tsx"

  # The lockfile of a client last installed in early 2024. A real one also
  # lists the transitive packages; guget reads the direct ones.
  local lock=$ws/src/client/package-lock.json entries="" name version
  while read -r name version; do
    entries+=",
    \"node_modules/$name\": { \"version\": \"$version\" }"
  done <<'EOF'
@tanstack/react-query 5.24.1
axios 1.6.7
react 18.2.0
react-dom 18.2.0
react-router-dom 6.22.1
@types/react 18.2.56
@vitejs/plugin-react 4.2.1
eslint 8.56.0
typescript 5.3.3
vite 5.1.4
EOF
  {
    echo '{'
    echo '  "name": "bookshelf-client",'
    echo '  "version": "0.1.0",'
    echo '  "lockfileVersion": 3,'
    echo '  "requires": true,'
    echo '  "packages": {'
    echo '    "": { "name": "bookshelf-client", "version": "0.1.0" }'"$entries"
    echo '  }'
    echo '}'
  } >"$lock"

  if command -v dotnet >/dev/null; then
    dotnet restore "$ws/tests/Bookshelf.Api.Tests/Bookshelf.Api.Tests.csproj" >/dev/null
  fi
}

make_pricing() {
  local ws=$projects/pricing
  mkdir -p "$ws/app"

  cat >"$ws/requirements.txt" <<'EOF'
fastapi==0.109.0
uvicorn[standard]==0.27.0
pydantic==2.6.1
sqlalchemy==2.0.25
httpx==0.26.0
jinja2==3.1.2
requests==2.31.0
python-multipart==0.0.6
EOF

  cat >"$ws/requirements-dev.txt" <<'EOF'
-r requirements.txt
pytest==8.0.0
ruff==0.2.1
mypy==1.8.0
EOF
  echo 'from fastapi import FastAPI

app = FastAPI()' >"$ws/app/main.py"
}

make_edge_api() {
  local ws=$projects/edge-api
  mkdir -p "$ws/src"

  # Pin exact versions while bun writes the lockfile, then loosen them to
  # ranges, as if the lockfile were from an install two years ago.
  write_edge_package() {
    cat >"$ws/package.json" <<EOF
{
  "name": "edge-api",
  "module": "src/index.ts",
  "type": "module",
  "scripts": {
    "dev": "bun --hot src/index.ts"
  },
  "dependencies": {
    "@hono/zod-validator": "${1}0.2.1",
    "drizzle-orm": "${1}0.29.3",
    "hono": "${1}4.0.5",
    "jose": "${1}5.2.2",
    "zod": "${1}3.22.4"
  },
  "devDependencies": {
    "@types/bun": "${1}1.0.7",
    "drizzle-kit": "${1}0.20.14",
    "typescript": "${1}5.3.3"
  }
}
EOF
  }
  write_edge_package ""
  (cd "$ws" && bun install --lockfile-only --silent)
  write_edge_package "^"
  # The lockfile repeats package.json's specifiers; loosen them there too.
  sed -E -i 's/^( +"[^"]+": ")([0-9])/\1^\2/' "$ws/bun.lock"
  echo 'import { Hono } from "hono"

export default new Hono().get("/health", (c) => c.text("ok"))' >"$ws/src/index.ts"
}

rm -rf "$projects"
make_bookshelf
make_pricing
make_edge_api
if [[ ${1:-} == workspace ]]; then
  echo "$projects"
  exit 0
fi

for tool in vhs ttyd ffmpeg; do
  command -v "$tool" >/dev/null || { echo "demo.sh: $tool is not on PATH" >&2; exit 1; }
done
mkdir -p "$work/bin"
(cd "$repo/guget" && go build -o "$work/bin/guget" .)
cd "$repo"
GUGET_DEMO_PROJECTS=$projects PATH="$work/bin:$PATH" vhs .scripts/demo.tape
echo "wrote docs/demo.gif and docs/screenshot.png"
