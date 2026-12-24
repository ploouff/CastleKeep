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

	old=$(as "cd $app && git rev-parse --short HEAD")
	echo "Getting the newest version from GitHub..."
	if ! as "cd $app && git pull --ff-only -q"; then
		echo
		echo "git pull didn't work (the reason is above). Nothing was changed."
		exit 1
	fi
	new=$(as "cd $app && git rev-parse --short HEAD")
	built=$(cat "$app/console/castlekeep.built" 2>/dev/null)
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

	echo "Building $new (a minute or so)..."
	if ! as "cd $app/console && go build -o castlekeep.new . && mv castlekeep.new castlekeep && echo $new > castlekeep.built"; then
		rm -f "$app/console/castlekeep.new"
		echo
		echo "The build failed (the reason is above). The programs still run the version they had."
		exit 1
	fi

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
			exit 1
		fi
	fi
	echo
	echo "Done: version $new is running. Friends get it when they reload the page."
}

main "$@"
exit
