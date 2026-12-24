# Aurora README Demo
# Render from the repository root with Charm's VHS:
#   vhs demo/aurora.tape
# Requires: vhs, ttyd, ffmpeg (sudo pacman -S vhs ttyd ffmpeg)

Output demo/aurora.gif

Require go

Set Shell "bash"
Set FontFamily "JetBrains Mono"
Set FontSize 15
Set Width 960
Set Height 580
Set Padding 20
Set Framerate 30
Set TypingSpeed 45ms
Set Theme "Catppuccin Mocha"
Set WindowBar Colorful
Set BorderRadius 8

# Prepare a clean prompt and fresh local build off-camera.
Hide
Type 'go build -o /tmp/aurora . && export PATH="/tmp:$PATH" && export PS1="$ "'
Enter
Sleep 3s
Type "clear"
Enter
Sleep 300ms
Show

# 1. Machine health + .pacnew + orphan check
Type "aurora doctor"
Enter
Wait+Screen@15s /All checks passed|optional check|failed/
Sleep 2.5s

# 2. Automatic -bin vs source prompt on AUR install (dry-run)
Type "clear"
Enter
Sleep 300ms
Type "aurora install paru --from aur --dry-run"
Enter
Wait+Screen@15s /Enter choice/
Sleep 1.8s
Enter
Wait+Screen@15s /Dry run:/
Sleep 2.5s

# 3. Everyday Arch diagnostics without memorizing pacman flags
Type "clear"
Enter
Sleep 300ms
Type "aurora why pacman"
Enter
Wait+Screen@10s /Required by:/
Sleep 1.8s
Type "aurora owns /usr/bin/pacman"
Enter
Wait+Screen@10s /is owned by pacman/
Sleep 2.5s
