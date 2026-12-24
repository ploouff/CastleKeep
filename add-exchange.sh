#!/bin/sh
# Adds another exchange to a server set up with SERVER.md, so wallets can compare
# prices between them. Run it as root, once:
#
#     sh /home/castlekeep/CastleKeep/add-exchange.sh South
#
# It makes the service castlekeep-exchange-south, adds /x/south/ to Caddy's
# settings (keeping a copy of the old ones), starts it, and prints its admin
# link. The exchange that's there already isn't touched or restarted. Running it
# again only does what's missing, and prints the admin link again.
#
# To remove it: systemctl disable --now castlekeep-exchange-south, then delete
# /etc/systemd/system/castlekeep-exchange-south.service. Settle the vaults at it
# first (or wallets have to exit): its file, exchange-south.json, holds its keys.

main() {
	if [ "$(id -u)" -ne 0 ]; then
		echo "Run this as root: log in as root, or put sudo in front."
		exit 1
	fi
	name=${1:-South}
	id=$(echo "$name" | tr 'A-Z' 'a-z')
	case "$name" in
	*[!A-Za-z0-9_-]* | -*)
		echo "Use only letters, digits, - and _ in the name, for example South."
		exit 1
		;;
	esac
	if [ ${#name} -gt 32 ] || [ "$id" = "north" ]; then
		echo "Pick another name (up to 32 letters; the first exchange is North)."
		exit 1
	fi

	user=castlekeep
	app=${CASTLEKEEP_APP:-/home/$user/CastleKeep} # these three are only for trying the script elsewhere
	units=${CASTLEKEEP_UNITS:-/etc/systemd/system}
	caddy=${CASTLEKEEP_CADDY:-/etc/caddy/Caddyfile}
	service=castlekeep-exchange-$id
	unit=$units/$service.service
	if [ ! -x "$app/console/castlekeep" ] || [ ! -f "$units/castlekeep-exchange.service" ]; then
		echo "There's no Castlekeep exchange in $app. This script is for a server set up with SERVER.md."
		exit 1
	fi

	# 1. The service, on the first free port from 9201.
	if [ -f "$unit" ]; then
		port=$(sed -n 's/.* -port \([0-9][0-9]*\).*/\1/p' "$unit" | head -n 1)
		echo "The service $service is there already (port $port)."
		if [ -z "$port" ]; then
			echo "It has no -port in $unit: add one, or delete that file and run this again."
			exit 1
		fi
	else
		port=9201
		while grep -qs -- "-port $port " "$units"/castlekeep-exchange-*.service; do
			port=$((port + 1))
		done
		free=$(awk '/^MemAvailable:/ {print int($2 / 1024)}' /proc/meminfo 2>/dev/null)
		if [ -n "$free" ] && [ "$free" -lt 200 ]; then
			echo "Careful: only $free MB of memory is free. Another exchange needs about 100 MB; SERVER.md says how to add swap."
		fi
		cat >"$unit" <<END
[Unit]
Description=Castlekeep exchange $name (shared)
After=castlekeep-chains.service

[Service]
User=$user
WorkingDirectory=$app/console
ExecStart=$app/console/castlekeep exchange -name $name -port $port -shared -no-browser
Restart=on-failure

[Install]
WantedBy=multi-user.target
END
		echo "Made the service $service (port $port)."
	fi
	if ! { systemctl daemon-reload && systemctl enable -q "$service" && systemctl start "$service"; }; then
		echo "It didn't start. See why with: journalctl -u $service -n 50"
		exit 1
	fi

	# 2. Caddy: wallets reach it at /x/<name>/, right after the block for /exchange/.
	if grep -q "/x/$id/\*" "$caddy" 2>/dev/null; then
		echo "Caddy passes /x/$id/ on already."
	else
		new=$(mktemp)
		awk -v id="$id" -v port="$port" '
			{ print }
			/^[ \t]*handle_path[ \t]+\/exchange\/\*[ \t]*\{/ { inside = 1; depth = 0 }
			inside {
				line = $0
				depth += gsub(/\{/, "", line) - gsub(/\}/, "", line)
				if (depth == 0) {
					inside = 0
					print "\tredir /x/" id " /x/" id "/"
					print "\thandle_path /x/" id "/* {"
					print "\t\treverse_proxy 127.0.0.1:" port
					print "\t}"
				}
			}' "$caddy" >"$new"
		if ! grep -q "/x/$id/\*" "$new" || ! caddy adapt --config "$new" --adapter caddyfile >/dev/null 2>&1; then
			rm -f "$new"
			echo
			echo "Couldn't add it to $caddy by itself: nothing was changed there."
			echo "Add these lines after the block for /exchange/* yourself, then: systemctl reload caddy"
			printf '\tredir /x/%s /x/%s/\n\thandle_path /x/%s/* {\n\t\treverse_proxy 127.0.0.1:%s\n\t}\n' "$id" "$id" "$id" "$port"
			exit 1
		fi
		old="$caddy.before-$id"
		cp -p "$caddy" "$old"
		cat "$new" >"$caddy" # (keeps the file's owner and permissions)
		rm -f "$new"
		if ! systemctl reload caddy; then
			cat "$old" >"$caddy"
			systemctl reload caddy
			echo "Caddy didn't take the new settings, so the old ones are back. See why with: journalctl -u caddy -n 30"
			exit 1
		fi
		echo "Caddy passes /x/$id/ on to it now (the old settings: $old)."
	fi

	# 3. Its admin link, once it runs.
	echo "Waiting for it to start..."
	i=0
	link=""
	while [ $i -lt 30 ] && [ -z "$link" ]; do
		sleep 2
		link=$(journalctl -u "$service" --no-pager -o cat 2>/dev/null | sed -n 's|.*https://<your server>\(/x/[^ ]*\).*|\1|p' | tail -n 1)
		i=$((i + 1))
	done
	if [ -z "$link" ] || ! systemctl is-active -q "$service"; then
		echo "It isn't running yet. See why with: journalctl -u $service -n 50"
		exit 1
	fi
	site=$(sed -n 's/^\([A-Za-z0-9.-]*\.[A-Za-z0-9.-]*\)[ \t]*{.*/\1/p' "$caddy" | head -n 1)
	echo
	echo "Done: the exchange $name is running. Wallets find it within a minute."
	echo
	echo "Its admin page (keep this link to yourself):"
	echo "  https://${site:-<your server>}$link"
	echo
	echo "One thing left: it needs test coins of its own. Open that page, choose Funds, and"
	echo "send faucet coins to the address of each network you want it on. Signet and Sepolia"
	echo "are enough to start with; the others just stay closed there until they get some."
}

main "$@"
exit
