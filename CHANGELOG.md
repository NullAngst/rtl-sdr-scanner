# Changelog

Format: [Better Changelogs](https://github.com/NullAngst/Better_Changelogs)

## 2026.12.23 - V1.1.0 - Bug fixes, faster audio start

* SECURITY: Fixed the login limit being easy to get around behind a proxy that adds its own X-Forwarded-For line instead of extending the existing one, like HAProxy. The server read the line the visitor sent.
* Fixed Apply settings doing nothing. The browser rejected the default dwell and swing values and blocked the form without a message, so with those defaults in place no setting could be changed from the page.
* Fixed Listen taking 6 to 14 seconds to start in Chrome. It now starts in a fraction of a second.
* Changed the stream to 64 kbps at every sample rate. Chrome holds a fixed number of bytes before it plays, so the old 16 to 48 kbps put listeners up to 16 seconds behind live. It's about 5 now.
* Fixed short dropouts in the first second after each hop.
* Fixed the scan restarting rtl_fm over and over when there is only one channel to scan, which missed 1 to 3 seconds each time. It now stays put, and Skip says there is nowhere to go.
* Fixed the scan stopping after five rtl_fm failures in total. It now takes five in a row, as intended, so an occasional USB hiccup can't end an overnight scan.
* Fixed an rtl_fm error staying on the page after the scan recovered.
* Fixed Resume on a locked-out channel staying there for as long as it made noise.
* Fixed clicking a channel to tune to it being refused when every channel is locked out.
* Fixed deleting the channel you are holding on leaving the scan parked on the next one.
* Fixed editing a channel rounding its frequency to 100 Hz. 453.00625 was saved as 453.0063 even if you only changed the label. Check any channel you have edited that needs more than four decimals.
* Fixed FM turning to noise at the 11025 Hz sample rate when the dongle is about 500 Hz or more off frequency.
* Fixed the end of one transmission playing at the start of the next in RF carrier mode.
* Fixed one value of the wrong type in config.json, like "gain": 40 without quotes, throwing out every channel and the password. Only that value goes back to its default, and a copy of your original is kept.
* Fixed a config.json that can't be opened being renamed and replaced with an empty one. The program now says why and exits.
* Fixed a damaged password hash in config.json locking you out. You get a new one-time password in the log.
* Fixed the channel list being redrawn on every hop, which lost clicks, took the keyboard focus away, and changed "Sure?" back to "Del" while a second click would still delete.
* Fixed the meter and squelch tag showing the last channel's reading while the next one starts, the status dot never turning red on an error, and a volume of 0 coming back as 80% on reload.
* Fixed a missing lame filling the log with a line every second. It now backs off to one every 30 seconds.
* Added a 30 MB limit on the container log in docker-compose.yml, since every hop logs about a dozen lines and Docker keeps them forever by default. Paste the new file into your stack to get it.

Why: The settings form had never worked with the default values, and going through the rest of the code to find out why turned up the others.

## 2026.11.12 - V1.0.1 - Backend overhaul, UX overhaul

* Rewrote the server in Go as one static binary with no third-party modules, replacing the Python, Flask, Flask-SocketIO and NumPy stack
* rtl_fm is now run by a single supervisor goroutine that owns the process, so two can never fight over the dongle, and a dead rtl_fm can no longer leave the page stuck on SCANNING
* Audio is now a normal MP3 stream at /stream.mp3 encoded by lame, replacing base64 PCM over Socket.IO into a hand-built Web Audio player. Plays on phones with the screen off and in VLC
* lame runs continuously and gets silence between hops, so listeners keep one unbroken stream
* New listeners get the last two seconds of audio up front, so Listen starts much sooner
* Live state and the signal meter go over Server-Sent Events; Socket.IO and the vendored client are gone
* Channels have stable IDs instead of list positions, fixing edits and deletes landing on the wrong channel while the list changed
* Added: tune by clicking a channel (tunes and holds), lockout per channel, reorder, edit, and the squelch threshold drawn on the meter
* Added WBFM to the UI; removed RAW mode (it was never listenable). Old RAW channels become FM
* Frequencies are entered in MHz; plain Hz values still work
* AM, USB and LSB now use rtl_fm's DC filter, and the level meter removes DC, so an idle AM carrier no longer reads as signal
* Squelch level, swing and dwell changes apply live without restarting rtl_fm
* Added a device setting for hosts with more than one dongle
* Sessions are an HttpOnly, SameSite=Strict cookie instead of a token in localStorage; cross-site admin requests are refused
* Passwords are PBKDF2-SHA256 with 600,000 rounds. The one-time password is still logged on first start, and the server now refuses admin actions until it is replaced
* Strict Content-Security-Policy; fonts are served by the app instead of Google Fonts
* A config file that fails to parse is moved aside instead of overwritten; bad individual values fall back to defaults with a log line
* Reads the old Python config.json on first start and converts channels and settings
* Six themes: CRT (the original look), Light, Dark, Verdigris, Kawaii Light, Kawaii Dark
* GitHub Actions: checks on pushes and PRs; on a manual run from a release tag it attaches static binaries for amd64, arm64 and armv7 and pushes a multi-arch image to GHCR
* docker-compose.yml now pulls the published image, so Portainer no longer needs a local build
* Healthcheck uses the binary itself instead of Python

Why: The code had grown into layers of fixes on top of two bad choices, restarting rtl_fm from tangled thread state and pushing raw PCM through Socket.IO into a custom player. Most of the 1,250-line server was patching around those. Starting over on a plain supervisor and a plain MP3 stream removed the reason for most of that code. The rtl_fm engine was kept on purpose to keep every mode, the live meter and instant skip and hold, at the cost of 1 to 3 seconds per hop.
