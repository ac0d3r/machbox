#!/bin/sh
# Turns off macOS services that runs do not need: Siri, AirDrop, Spotlight,
# widgets, media analysis, automatic updates and the like, and sets a plain
# wallpaper. With SIP off, also removes the Siri, Spotlight, dictionary and
# language assets, about 740 MB. Machbox Setup runs it as root; the services
# stay off from the next boot.
#
# Left alone, as samples may use them or be judged by them: Gatekeeper,
# XProtect, TCC, contacts, calendars, notifications, Shortcuts and logs. So is
# softwareupdated, which installs Rosetta and the Command Line Tools.
#
# usage: trim.sh <user>
set -eu
PATH=/usr/bin:/bin:/usr/sbin:/sbin

[ $# -eq 1 ] || { echo "usage: trim.sh <user>" >&2; exit 2; }
user=$1
uid=$(id -u "$user")

# Without com.apple.; a label this macOS does not have is skipped.
agents="
Siri.agent assistantd assistant_service assistant_cdmd corespeechd
siriinferenced siriknowledged sirittsd SiriTTSTrainingAgent parsecd parsec-fbf
suggestd proactived duetexpertd knowledgeconstructiond
intelligenceflowd intelligencecontextd intelligenceplatformd generativeexperiencesd
sharingd rapportd RapportUIAgent sidecar-relay sidecar-display-agent
AirPlayUIAgent amp.mediasharingd cmio.ContinuityCaptureAgent
Spotlight corespotlightd managedcorespotlightd metadata.mdbulkimport
spotlightknowledged spotlightknowledged.importer spotlightknowledged.updater
mediaanalysisd photoanalysisd cloudphotod itunescloudd
chronod newsd tipsd weatherd homed homeenergyd gamed sportsd watchlistd financed
navd Maps.mapspushd Maps.mapssyncd maps.destinationd
ap.promotedcontentd ap.adprivacyd amsengagementd triald
ScreenTimeAgent UsageTrackingAgent routined accessibility.heard
findmy.findmylocateagent icloud.searchpartyuseragent
imagent telephonyutilities.callservicesd SoftwareUpdateNotificationManager
accessibility.axassetsd voicebankingd remindd email.maild icloudmailagent
StatusKitAgent sociallayerd milod familycircled askpermissiond AssetCache.agent
"
daemons="
rapportd triald.system backupd backupd-helper idleassetsd
findmymacd findmy.findmybeaconingd icloud.searchpartyd
nfcd nearbyd
AssetCache.builtin AssetCacheManagerService AssetCacheTetheratorService
analyticsd audioanalyticsd ecosystemanalyticsd wifianalyticsd SubmitDiagInfo
"

# disable <domain> <dir> <label>...
disable() {
	domain=$1 dir=$2
	shift 2
	n=0
	for l; do
		[ -e "$dir/com.apple.$l.plist" ] || continue
		launchctl disable "$domain/com.apple.$l"
		n=$((n + 1))
	done
	# launchctl can report success and change nothing: look.
	state=$(launchctl print-disabled "$domain")
	for l; do
		[ -e "$dir/com.apple.$l.plist" ] || continue
		case $state in
		*"\"com.apple.$l\" => disabled"*) ;;
		*) echo "com.apple.$l is still enabled in $domain" >&2; exit 1 ;;
		esac
	done
	echo "Disabled $n services in $domain"
}
# shellcheck disable=SC2086 # lists of labels
disable "gui/$uid" /System/Library/LaunchAgents $agents
# shellcheck disable=SC2086
disable system /System/Library/LaunchDaemons $daemons

echo "Turning off Spotlight indexing"
# Fails for volumes without an index, such as the MachboxGuest one.
mdutil -a -i off >/dev/null 2>&1 || true

as_user() { launchctl asuser "$uid" sudo -u "$user" "$@"; }
as_user defaults write com.apple.assistant.support "Assistant Enabled" -bool false
as_user defaults write com.apple.NetworkBrowser DisableAirDrop -bool true

echo "Setting a plain wallpaper"
# The default one is a video. AppKit needs no permission, System Events does.
as_user osascript -l JavaScript >/dev/null <<'EOF' || echo "Could not set the wallpaper" >&2
ObjC.import("AppKit")
const url = $.NSURL.fileURLWithPath("/System/Library/Desktop Pictures/Solid Colors/Black.png")
if (!url.checkResourceIsReachableAndReturnError(null)) throw new Error("no such picture")
for (const screen of $.NSScreen.screens.js) {
	if (!$.NSWorkspace.sharedWorkspace.setDesktopImageURLForScreenOptionsError(url, screen, $({}), null))
		throw new Error("refused")
}
EOF

echo "Turning off automatic updates"
su=/Library/Preferences/com.apple.SoftwareUpdate
defaults write $su AutomaticCheckEnabled -bool false
defaults write $su AutomaticDownload -bool false
defaults write $su AutomaticallyInstallMacOSUpdates -bool false
defaults write /Library/Preferences/com.apple.commerce AutoUpdate -bool false

# On the data volume, so the system's seal stays intact, but SIP protects them.
if csrutil status | grep -q 'status: disabled'; then
	echo "Removing Siri, Spotlight, dictionary and language assets"
	for a in UAF_Siri_Understanding UAF_Siri_PlatformAssets SpotlightResources \
		DictionaryServices_dictionaryOSX LinguisticData; do
		rm -rf "/System/Library/AssetsV2/com_apple_MobileAsset_$a" ||
			echo "Could not remove all of $a" >&2
	done
else
	echo "SIP is on: keeping the assets"
fi

# Machbox Setup shows it as done.
defaults write /Library/Preferences/dev.machbox.guest trimmed -bool true
chmod 644 /Library/Preferences/dev.machbox.guest.plist
echo "Done. Takes effect at the next boot."
