# VHS tape for docs/demo.gif and docs/screenshot.png. Run .scripts/demo.sh,
# which builds guget, creates the demo repository, and sets
# GUGET_DEMO_WORKSPACE. The recording opens one repository with .NET, npm,
# Go, and Python projects and brings all of them up to date in one session.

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

# No user settings and no update notice; the prompt names the repository.
Hide
Type "export GUGET_CONFIG=$(mktemp) GUGET_THEME=auto-dark GUGET_NO_UPDATE_CHECK=1 PS1='\W $ ' && cd $GUGET_DEMO_WORKSPACE && clear"
Enter
Sleep 500ms
Show

# 1. One list: every project of every ecosystem in the repository, worst
#    first, with the advisories each version has.
Type "guget"
Sleep 400ms
Enter
Wait+Screen@90s /golang\.org\/x\/net +v0\.20\.0 +v\d/
Wait+Screen@30s /Azure\.Identity +1\.10\.4 +1\.\d+/
Sleep 2.5s

# 2. Azure.Identity has advisories; the detail says what u writes: the
#    version in Directory.Packages.props, which both .NET projects take. Its
#    new version needs a newer System.Text.Json, so u asks to move both.
Tab
Sleep 3s
Screenshot docs/screenshot.png
Type "u"
Wait+Screen@30s /Cancel/
Sleep 3s
Right
Sleep 500ms
Enter
Wait+Screen@30s /Updated Azure\.Identity/
Sleep 2.5s

# 3. Ctrl+U updates everything shown, in every ecosystem, after one
#    question. Swashbuckle and TypeScript are pinned on purpose and stay.
Ctrl+U
Wait+Screen@30s /Update \d+ packages\?/
Sleep 3.5s
Right
Sleep 500ms
Enter
Wait+Screen@30s /Updated \d+ packages/
Sleep 3s
Type "G"
Sleep 3s
Type "g"
Sleep 1s

# 4. R restores every project with its own package manager: dotnet, bun,
#    and go, which bring the lockfiles up to date.
Type "R"
Wait+Screen@120s /Restored \d+ projects/
Sleep 3.5s
Type "q"
Sleep 800ms
