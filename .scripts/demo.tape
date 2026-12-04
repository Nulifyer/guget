# VHS tape for docs/demo.gif and docs/screenshot.png. Run .scripts/demo.sh,
# which builds guget, creates the demo projects, and sets
# GUGET_DEMO_PROJECTS. The recording visits three projects, cutting between
# them while hidden.

Output docs/demo.gif

Set Shell "bash"
Set FontFamily "JetBrainsMono Nerd Font Mono"
Set FontSize 15
Set Width 1440
Set Height 860
Set Padding 18
Set Theme "GitHub Dark"
Set Framerate 24
Set TypingSpeed 60ms

# No user settings and no update notice; the prompt names the project.
Hide
Type "export GUGET_CONFIG=$(mktemp) GUGET_THEME=auto-dark GUGET_NO_UPDATE_CHECK=1 PS1='\W $ ' && cd $GUGET_DEMO_PROJECTS/bookshelf && clear"
Enter
Sleep 500ms
Show

# 1. An ASP.NET Core API under central package management, with a React
#    client: NuGet and npm in one list, worst first.
Type "guget"
Sleep 400ms
Enter
Wait+Screen@60s /Azure\.Identity +1\.10\.4 +1\.21\.0/
Wait+Screen@30s /axios +\^1\.6\.7 +1\.\d+\.\d/
Sleep 2s

# Azure.Identity has two advisories and is deprecated. u updates it in
# Directory.Packages.props.
Tab
Sleep 2.5s
Screenshot docs/screenshot.png
Type "u"
Sleep 2s

# Just the client's npm packages: axios has a run of advisories.
Type "e"
Sleep 500ms
Type "e"
Sleep 3s
Type "u"
Sleep 2s
Type "q"
Sleep 500ms

# 2. A Python service with pinned requirements.
Hide
Type "cd ../pricing && clear"
Enter
Sleep 300ms
Show
Type "guget"
Sleep 400ms
Enter
Wait+Screen@60s /uvicorn +==0\.27\.0 +0\.27\.0 \(/
Sleep 1.5s

# jinja2 3.1.2 has advisories fixed in 3.1.6. The pin has no room to move,
# so a rewrites it to the latest version.
Tab
Down
Sleep 2.5s
Type "a"
Sleep 2s
Type "q"
Sleep 500ms

# 3. A Bun API.
Hide
Type "cd ../edge-api && clear"
Enter
Sleep 300ms
Show
Type "guget"
Sleep 400ms
Enter
Wait+Screen@60s /typescript dev +\^5\.3\.3 +5\.\d+\.\d/
Sleep 1.5s

# hono's fixes are inside its range: u raises the range, then r runs bun to
# update bun.lock.
Tab
Down
Sleep 2.5s
Type "u"
Sleep 1.5s
Type "r"
Wait+Screen@30s /bun\.lock|lockfile/
Sleep 2.5s
Type "q"
Sleep 800ms
