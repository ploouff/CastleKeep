#!/bin/sh
# Is the hammering (programs/hammer.rs) any good? This builds copies of the two
# vault programs with a mistake put in on purpose, one at a time, and hammers
# each: every one has to be found. The real programs aren't touched. Run it in
# Linux or WSL after build.sh; it takes a few minutes.
#   sh mistakes.sh [how many at once, default 4]
set -e
cd "$(dirname "$0")"
PATH="$HOME/.local/share/solana/install/active_release/bin:$HOME/.cargo/bin:$PATH"
CARGO_TARGET_DIR="${CARGO_TARGET_DIR:-$HOME/castlevault-target}"
export PATH CARGO_TARGET_DIR
work="$HOME/castlevault-mistakes"
mkdir -p "$work"
for p in castlevault castlevault-usd; do
	cargo test --offline -p "$p" --test hammer --no-run 2>"$work/build.log" || { cat "$work/build.log"; exit 1; }
	sed -n 's/.*Executable.*(\(.*\))/\1/p' "$work/build.log" >"$work/$p.test"
done
# Each line: which programs | what it says | what it says instead.
cat >"$work/list" <<'LIST'
both|nonce > v.nonce|nonce >= v.nonce
both|!v.has_state \|\| nonce > v.nonce|true
both|now()?.1 < v.deadline()|now()?.1 <= v.deadline()
both|t >= v.deadline()|t + 1 >= v.deadline()
both|if v.has_state { v.user_amount } else { v.user_deposit }|v.user_amount
both|need(slot > v.opened, No::TooSoon)?;|let _ = slot;
both|need(v.paid & side == 0, No::AlreadyPaid)?;|
both|v.paid == USER_PAID \| EXCHANGE_PAID|true
both|now()?.1 >= v.ended.saturating_add(v.exit_delay)|true
both|now()?.1 >= v.ended.saturating_add(v.exit_delay)|now()?.1 > v.ended.saturating_add(v.exit_delay)
both|&& d[AT_KEYS + 32..AT_SIGS] == v.exchange|
both|&& d[AT_KEYS..AT_KEYS + 32] == v.user|
both|&& d[..AT_KEYS] == head|&& (true \|\| d[..AT_KEYS] == head)
both|&& d[AT_MSG..] == msg[..n]|
both|b"castlekeep-settle"|b"castlekeep-state"
both|need(v.exit_start == 0, No::ExitRunning)?;|
both|need(exchange.address().as_array() == &v.exchange, No::NotTheExchange)?;|
both|need(who == &v.user \|\| who == &v.exchange, No::NotAParty)?;|let _ = who;
both|need(caller.is_signer(), No::MustSign)?;|
both|need(user_amount <= v.amount, No::SplitTooLarge)?;|
both|(EXCHANGE_PAID, v.amount - v.user_amount)|(EXCHANGE_PAID, v.amount)
both|need(user.address().as_array() == &v.user, No::WrongAddress)?;|
both|deposit: amount,|deposit: 0,
castlevault-usd|need(to.address() == &address, No::WrongAddress)?;|let _ = address;
castlevault-usd|need(purse.address() == &address, No::WrongAddress)|Ok(())
LIST
one() {
	n=$1
	line=$(sed -n "${n}p" "$work/list" | sed 's/\\|/\x01/g')
	for p in castlevault castlevault-usd; do
		case "$line" in both*) ;; "$p|"*) ;; *) continue ;; esac
		at="$work/$p-$n"
		rm -rf "$at/src"
		mkdir -p "$at/src"
		cp "programs/$p/Cargo.toml" "$at/"
		cp Cargo.lock "$at/"
		printf '\n[workspace]\n[profile.release]\noverflow-checks = true\n' >>"$at/Cargo.toml"
		FROM=$(echo "$line" | cut -d'|' -f2 | tr '\001' '|') TO=$(echo "$line" | cut -d'|' -f3 | tr '\001' '|') \
			python3 -I -c 'import os,sys
s, a = open(sys.argv[1]).read(), os.environ["FROM"]
if a not in s: sys.exit("not in the program any more: " + a)
open(sys.argv[2], "w").write(s.replace(a, os.environ["TO"]))' "programs/$p/src/lib.rs" "$at/src/lib.rs" || { echo "$p $n: BROKEN"; continue; }
		if ! CARGO_TARGET_DIR="$at/target" cargo-build-sbf --offline --manifest-path "$at/Cargo.toml" >"$at/build.log" 2>&1; then
			echo "$p $n: BROKEN (doesn't build, $at/build.log)"
			continue
		fi
		so="$at/target/deploy/$(echo "$p" | tr - _).so"
		what=$(echo "$line" | cut -d'|' -f2,3 | tr '\001|' '| ')
		if CASTLEKEEP_HAMMER_SO="$so" "$(cat "$work/$p.test")" rules >"$at/out.log" 2>&1; then
			echo "$p $n: NOT FOUND: $what"
		else
			echo "$p $n: found $(sed -n 's/^\(after [0-9]* transactions\).*/\1/p' "$at/out.log" | head -1)"
		fi
	done
}
all=$(wc -l <"$work/list")
many=${1:-4}
i=0
while [ $i -lt "$many" ]; do
	i=$((i + 1))
	(n=$i; while [ $n -le "$all" ]; do one $n; n=$((n + many)); done) &
done | tee "$work/result"
wait
echo "$(grep -c ': found' "$work/result") found, $(grep -vc ': found' "$work/result" || true) not"
[ "$(grep -vc ': found' "$work/result")" = 0 ]
