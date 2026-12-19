#!/bin/bash
# shellcheck disable=SC2154 # step and OUT come from check.sh
# parity-term.sh: the set term of the step parity. parity.sh sources it; the
# objects are in parity-term.yaml. Terminating endpoints (KEP-1669,
# ProxyTerminatingEndpoints, GA in 1.28), in three states of the Service
# term, one after the other:
#
#   term-mixed       web-term-a is deleted and terminating, but still
#                    serving; web-term-b is ready. kube-proxy uses only the
#                    ready endpoint while there is one: 20 requests all
#                    reach web-term-b.
#   term-serving     web-term-b is deleted too: both endpoints are
#                    terminating and serving. With no ready endpoint left,
#                    kube-proxy falls back to the serving terminating ones:
#                    20 requests reach both, none fails.
#   term-notserving  the readiness probe of both fails (the script removes
#                    /tmp/ready), so the EndpointSlice still lists them, but
#                    not serving. kube-proxy has no usable endpoint and
#                    rejects: refused.
#
# The preStop hook of the pods waits for /tmp/stop, not for a time, so the
# pods stay terminating on a slow node too; the script creates the file at
# the end. Each state has two barriers: the EndpointSlice (also asserted
# right after the measurement, so a pod that went away cannot make a case
# pass), and the data plane (requests until they show the new state).
#
# The pods have names that start with web- (parity_outcome), but the label
# app=term, not app=web: the cases headless and endpoints of the set base
# count the pods with app=web.

# shellcheck disable=SC2034 # step_parity reads PARITY_CASES_<set>
PARITY_CASES_term=(
	"term-mixed|one ready and one terminating serving endpoint, 20 requests|the ready one only, 20/20"
	"term-serving|two terminating serving endpoints, 20 requests|both, no failure"
	"term-notserving|two terminating endpoints that do not serve|refused"
)

# parity_term_slice <ns>: the endpoints of the Service term, sorted:
# "<pod>=<ready><serving><terminating>" with t (true), f (false) or - (not
# set), for example "web-term-a=ftt web-term-b=ttf".
parity_term_slice() {
	parity_get "get endpointslice -n $1 -l kubernetes.io/service-name=term -o jsonpath='{range .items[*].endpoints[*]}{.targetRef.name}={.conditions.ready},{.conditions.serving},{.conditions.terminating}{\" \"}{end}'" |
		tr ' ' '\n' | grep '=' | sort |
		awk -F'[=,]' '{ s = $1 "="; for (i = 2; i <= 4; i++) s = s ($i == "true" ? "t" : $i == "false" ? "f" : "-"); printf "%s%s", sep, s; sep = " " } END { print "" }'
}

# parity_term_until <node> <state>: polls the EndpointSlice (at most 40 s)
# until it is in the state (parity_term_slice). It prints the last state and
# fails when that is not the one.
parity_term_until() {
	local ns="parity-$1" start=$SECONDS got=""
	while ((SECONDS - start < 40)); do
		got="$(parity_term_slice "$ns")"
		[ "$got" != "$2" ] || break
		sleep 1
	done
	echo "$1, set term: EndpointSlice \"$got\" after $((SECONDS - start)) s (want \"$2\")" >>"$OUT/$step.txt"
	echo "$got"
	[ "$got" = "$2" ]
}

# parity_term_barrier <node> <url> <b10|a|refused>: requests from the client
# pod (at most 30 s) until the data plane shows the new state: 10 answers in
# a row from web-term-b, an answer from web-term-a, or a refused connection.
# It does not decide a case; the log has the time it took.
parity_term_barrier() {
	local cond
	# shellcheck disable=SC2016 # for the shell in the pod
	case "$3" in
	b10) cond='case "$o" in web-term-b*) n=$((n + 1)) ;; *) n=0 ;; esac; if [ $n -ge 10 ]; then ok=1; break; fi' ;;
	a) cond='case "$o" in web-term-a*) ok=1; break ;; esac' ;;
	*) cond='case "$o" in *refused*) ok=1; break ;; esac' ;;
	esac
	# shellcheck disable=SC2016 # for the shell in the pod
	parity_exec "$1" 's=$(date +%s); n=0; ok=0; while [ $(($(date +%s) - s)) -lt 30 ]; do o=$(wget -qO- -T '"$PARITY_BARRIER_T"' '"$2"' 2>&1); '"$cond"'; done; echo "barrier '"$3"': ok=$ok after $(($(date +%s) - s)) s"' >/dev/null
}

# parity_term_tally <outcomes...>: how often each outcome came, sorted, for
# example "web-term-a 9, web-term-b 11".
parity_term_tally() {
	printf '%s\n' "$@" | grep . | sort | uniq -c | awk '{ c = $1; $1 = ""; printf "%s%s %s", sep, substr($0, 2), c; sep = ", " } END { print (sep == "" ? "no answer" : "") }'
}

# parity_set_term <node>: runs the cases of the set term on the node and adds
# "<case>\t<result>" lines to $OUT/parity-<node>.tsv.
parity_set_term() {
	local node=$1 ns="parity-$1" res="$OUT/parity-$1.tsv" ip out got=() state p c
	ip="$(parity_get "get svc -n $ns term -o jsonpath={.spec.clusterIP}")"
	echo "$node, set term: term ClusterIP $ip" >>"$OUT/$step.txt"
	parity_barrier "$node" "http://$ip" answer >/dev/null

	# Each state: the EndpointSlice, the data plane, the requests, and the
	# EndpointSlice again. A case that misses its state gives the state.
	if ! state="$(parity_term_until "$node" "web-term-a=ttf web-term-b=ttf")"; then
		for c in term-mixed term-serving term-notserving; do
			printf '%s\tnot started: %s\n' "$c" "${state:-no endpoints}" >>"$res"
		done
		return
	fi

	run tab run "kubectl delete pod -n $ns web-term-a --wait=false"
	if state="$(parity_term_until "$node" "web-term-a=ftt web-term-b=ttf")"; then
		parity_term_barrier "$node" "http://$ip" b10
		out="$(parity_exec "$node" "$(parity_req "http://$ip" 20)")"
		mapfile -t got < <(parity_outcomes "$out")
		state="$(parity_term_until "$node" "web-term-a=ftt web-term-b=ttf")" || state="changed: $state"
	fi
	if [ "$state" != "web-term-a=ftt web-term-b=ttf" ]; then
		printf 'term-mixed\tslice %s\n' "${state:-without endpoints}" >>"$res"
	elif [ "$(parity_term_tally "${got[@]}")" = "web-term-b 20" ]; then
		printf 'term-mixed\tthe ready one only, 20/20\n' >>"$res"
	else
		printf 'term-mixed\t%s\n' "$(parity_term_tally "${got[@]}")" >>"$res"
	fi

	run tab run "kubectl delete pod -n $ns web-term-b --wait=false"
	if state="$(parity_term_until "$node" "web-term-a=ftt web-term-b=ftt")"; then
		parity_term_barrier "$node" "http://$ip" a
		out="$(parity_exec "$node" "$(parity_req "http://$ip" 20)")"
		mapfile -t got < <(parity_outcomes "$out")
		state="$(parity_term_until "$node" "web-term-a=ftt web-term-b=ftt")" || state="changed: $state"
	fi
	if [ "$state" != "web-term-a=ftt web-term-b=ftt" ]; then
		printf 'term-serving\tslice %s\n' "${state:-without endpoints}" >>"$res"
	elif [[ "$(parity_term_tally "${got[@]}")" =~ ^web-term-a\ ([0-9]+),\ web-term-b\ ([0-9]+)$ ]] &&
		[ $((BASH_REMATCH[1] + BASH_REMATCH[2])) = 20 ]; then
		printf 'term-serving\tboth, no failure\n' >>"$res"
	else
		printf 'term-serving\t%s\n' "$(parity_term_tally "${got[@]}")" >>"$res"
	fi

	for p in web-term-a web-term-b; do
		parity_exec "$node" "rm -f /tmp/ready" "$p" >/dev/null
	done
	if state="$(parity_term_until "$node" "web-term-a=fft web-term-b=fft")"; then
		parity_term_barrier "$node" "http://$ip" refused
		out="$(parity_exec "$node" "$(parity_req "http://$ip" 5)")"
		mapfile -t got < <(parity_outcomes "$out")
		state="$(parity_term_until "$node" "web-term-a=fft web-term-b=fft")" || state="changed: $state"
	fi
	if [ "$state" != "web-term-a=fft web-term-b=fft" ]; then
		printf 'term-notserving\tslice %s\n' "${state:-without endpoints}" >>"$res"
	elif [ "$(parity_term_tally "${got[@]}")" = "refused 5" ]; then
		printf 'term-notserving\trefused\n' >>"$res"
	else
		printf 'term-notserving\t%s\n' "$(parity_term_tally "${got[@]}")" >>"$res"
	fi

	# The preStop hooks end. busybox httpd as PID 1 ignores SIGTERM, and a
	# kubelet keeps the grace period of 300 s it started with, so the pods
	# would hold the namespace for minutes: delete them at once (--force).
	for p in web-term-a web-term-b; do
		parity_exec "$node" "touch /tmp/stop" "$p" >/dev/null
	done
	run tab run "kubectl -n parity-$node delete pod -l app=term --grace-period=0 --force --ignore-not-found --wait=false" >/dev/null
}
