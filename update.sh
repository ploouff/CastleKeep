#!/bin/sh
# Updates Castlekeep on a server set up with SERVER.md to the newest version on
# GitHub. Run it as root:
#
#     sh /home/castlekeep/CastleKeep/update.sh
#
# It gets the new version (git pull), builds it, restarts the four services
# (and any further exchanges, castlekeep-exchange-<name>) and waits until the
# wallet page is back. If the pull or the build fails, the
# programs keep running the version they had.
#
# If the new version turns out to be bad, this goes back to the one before it:
#
#     sh /home/castlekeep/CastleKeep/update.sh -back
#
# The exchange's and the watchtower's files stay as they are. (The next update
# goes to the newest version again.)
#
# Everything is inside main, which the shell reads whole before running it:
# git pull may replace this file while it runs.

main() {
	if [ "$(id -u)" -ne 0 ]; then
		echo "Run this as root: log in as root, or put sudo in front."
		exit 1
	fi
	user=castlekeep
	app=${CASTLEKEEP_APP:-/home/$user/CastleKeep} # the variable is only for trying the script elsewhere
	services="castlekeep-chains castlekeep-exchange castlekeep-watchtower castlekeep-web"
	for f in /etc/systemd/system/castlekeep-exchange-*.service; do
		if [ -f "$f" ]; then
			services="$services $(basename "$f" .service)"
		fi
	done
	if [ ! -d "$app/console" ]; then
		echo "There's no Castlekeep in $app. This script is for a server set up with SERVER.md."
		exit 1
	fi
	as() { su - "$user" -c "$1"; }
	at=$app/console

	if [ "$1" = "-back" ]; then
		back
		return
	fi

	old=$(as "cd $app && git rev-parse --short HEAD")
	echo "Getting the newest version from GitHub..."
	if ! as "cd $app && git pull --ff-only -q"; then
		echo
		echo "git pull didn't work (the reason is above). Nothing was changed."
		exit 1
	fi
	new=$(as "cd $app && git rev-parse --short HEAD")
	built=$(cat "$at/castlekeep.built" 2>/dev/null)
	if [ "$built" = "$new" ] && [ "$1" != "-again" ]; then
		echo "Already running the newest version ($new). Nothing to do."
		echo "(To build and restart anyway: sh $app/update.sh -again)"
		exit 0
	fi
	from=${built:-$old} # the version running now
	if [ "$from" != "$new" ] && as "cd $app && git cat-file -e $from" 2>/dev/null; then
		echo
		echo "What's new since $from:"
		as "cd $app && git log --no-merges --format='  - %s' $from..$new"
		echo
	fi

	# Ubuntu keeps newer versions of Go beside its usual one: the newest is used
	# that has everything the wallet page needs.
	go=""
	usr=${CASTLEKEEP_USR:-/usr}
	for d in $(ls -d "$usr"/lib/go-1.* 2>/dev/null | sort -V); do
		v=$(basename "$d")
		for f in "$usr/lib/$v/lib" "$usr/lib/$v/misc" "$usr/share/$v/lib" "$usr/share/$v/misc"; do
			if [ -x "$d/bin/go" ] && [ -f "$f/wasm/wasm_exec.js" ]; then
				go=$d/bin/go
			fi
		done
	done
	echo "Building $new with $(as "${go:-go} version" | cut -d' ' -f3) (a minute or so)..."
	keep=true # the version that ran until now, for -back
	if [ "$from" != "$new" ] && [ -f "$at/castlekeep" ]; then
		keep="cp -p castlekeep castlekeep.before && echo $from > castlekeep.before.built"
	fi
	if ! as "cd $at && ${go:-go} build -o castlekeep.new . && $keep && mv castlekeep.new castlekeep && echo $new > castlekeep.built"; then
		rm -f "$at/castlekeep.new"
		echo
		echo "The build failed (the reason is above). The programs still run the version they had."
		exit 1
	fi

	start
	echo
	echo "Done: version $new is running. Friends get it when they reload the page."
	hint
}

hint() {
	if [ -f "$at/castlekeep.before" ]; then
		echo "(To go back to the version before this one: sh $app/update.sh -back)"
	fi
}

# back puts the version from before the last update in place again. The sources
# go back too, because the wallet page is built from them.
back() {
	was=$(cat "$at/castlekeep.before.built" 2>/dev/null)
	if [ -z "$was" ] || [ ! -f "$at/castlekeep.before" ]; then
		echo "There's no earlier version to go back to. (Each update keeps the one before it, once.)"
		exit 1
	fi
	now=$(cat "$at/castlekeep.built" 2>/dev/null)
	echo "Going back from ${now:-this version} to $was..."
	if ! as "cd $app && git reset -q --keep $was"; then
		echo
		echo "The sources couldn't go back (the reason is above). Nothing was changed."
		exit 1
	fi
	if ! as "cd $at && mv castlekeep.before castlekeep && mv castlekeep.before.built castlekeep.built"; then
		echo
		echo "The program couldn't be put back (the reason is above)."
		exit 1
	fi
	start
	echo
	echo "Done: version $was is running again. Friends get it when they reload the page."
	echo "(sh $app/update.sh goes to the newest version on GitHub again.)"
}

# start restarts the services and waits until they're there.
start() {
	echo "Restarting the programs..."
	systemctl restart $services
	sleep 5
	bad=""
	for s in $services; do
		if ! systemctl is-active -q "$s"; then
			bad="$bad $s"
		fi
	done
	if [ -n "$bad" ]; then
		echo
		echo "These didn't start:$bad"
		echo "See why with: journalctl -u <name> -n 50   (for example journalctl -u castlekeep-exchange -n 50)"
		hint
		exit 1
	fi

	if command -v curl >/dev/null 2>&1; then
		echo "Waiting for the wallet page (it builds the browser wallet again: a minute or two)..."
		i=0
		while [ $i -lt 60 ]; do
			code=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:9500/ 2>/dev/null)
			if [ "$code" = "200" ]; then
				break
			fi
			sleep 5
			i=$((i + 1))
		done
		if [ "$code" != "200" ]; then
			echo "The wallet page isn't back after 5 minutes. See why with: journalctl -u castlekeep-web -n 50"
			hint
			exit 1
		fi
	fi
}

main "$@"
exit
