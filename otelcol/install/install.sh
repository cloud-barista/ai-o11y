#!/usr/bin/env bash
# Installs the ai-o11y collector on a Linux VM as the systemd service
# aio11y-otelcol: registers the VM as a target, fetches its collector
# configuration, checks it with the collector and starts the service.
#
#   sudo --preserve-env=AIO11Y_AUTH_TOKEN,AIO11Y_WRITE_PASSWORD,AIO11Y_WRITE_TOKEN ./install.sh \
#     --server http://ai-o11y:8094 --ns ns01 --infra infra01 --node node01 \
#     --binary ./aio11y-otelcol          (or --binary-url <URL>)
#
#   sudo --preserve-env=AIO11Y_AUTH_TOKEN ./install.sh --config-only
#                                        fetch the configuration again, reload
#
# Options:
#   --server URL        ai-o11y address; on a reinstall or --config-only the
#                       one saved at install is used when not given
#   --ns, --infra, --node
#                       the VM's CB-Tumblebug nsId, infraId and nodeId
#   --binary PATH       collector binary to install
#   --binary-url URL    collector binary to download
#                       (neither: keep the installed binary)
#   --gpm-binary PATH   aio11y-gpm, the helper the NVIDIA GPU receiver runs to
#                       read NVML GPM (MIG SM utilization), to install next to
#                       the collector (not given: keep the installed one, if any)
#   --config-only       fetch the configuration of the installed target and
#                       have the running collector reload it (SIGHUP, no
#                       restart; a restart when a write secret is given, as
#                       the service reads those at start); no registration,
#                       binary or unit change
#
# Environment:
#   AIO11Y_AUTH_TOKEN      ai-o11y's bearer token, when it requires one
#   AIO11Y_WRITE_PASSWORD  the backend write account's password, when the
#                          backend uses basic auth; kept from the last install
#                          when not given
#   AIO11Y_WRITE_TOKEN     the backend's write token, when the backend uses a
#                          bearer token; kept from the last install when not
#                          given. Without it such a configuration is refused:
#                          the collector does not start without its token
#
# Secrets are read from the environment only, so they never show in the
# process list. Installing again registers the VM again, which replaces its
# description, and replaces the binary, configuration and unit.
set -euo pipefail

usage() { sed -n '2,42p' "$0" | sed 's/^# \{0,1\}//'; }
die() { echo "install.sh: $*" >&2; exit 1; }

server='' ns='' infra='' node='' binary='' binary_url='' gpm_binary='' config_only=false
while (($#)); do
  case $1 in
    --server) server=${2:?--server needs a value}; shift ;;
    --ns) ns=${2:?--ns needs a value}; shift ;;
    --infra) infra=${2:?--infra needs a value}; shift ;;
    --node) node=${2:?--node needs a value}; shift ;;
    --binary) binary=${2:?--binary needs a value}; shift ;;
    --binary-url) binary_url=${2:?--binary-url needs a value}; shift ;;
    --gpm-binary) gpm_binary=${2:?--gpm-binary needs a value}; shift ;;
    --config-only) config_only=true ;;
    -h | --help) usage; exit 0 ;;
    *) usage >&2; die "unknown argument: $1" ;;
  esac
  shift
done

# AIO11Y_ROOT moves every installed path under another root, for tests.
root=${AIO11Y_ROOT:-/}
root=${root%/}
[[ -n $root || $(id -u) == 0 ]] || die "run as root"

here=$(cd "$(dirname "$0")" && pwd)
etc_dir=$root/etc/aio11y-otelcol
config=$etc_dir/config.yaml
env_file=$etc_dir/env
id_file=$etc_dir/target-id
server_file=$etc_dir/server
bin_path=$root/usr/local/bin/aio11y-otelcol
# The NVIDIA GPU receiver looks for aio11y-gpm next to the collector first.
gpm_path=$root/usr/local/bin/aio11y-gpm
unit=aio11y-otelcol
unit_path=$root/etc/systemd/system/$unit.service
# AIO11Y_SETTLE_SECONDS is how long a restarted collector runs before it must
# still be active, so one that exits on its configuration is caught; tests set 0.
settle=${AIO11Y_SETTLE_SECONDS:-5}
ident='^[A-Za-z0-9._-]+$'

[[ -n $binary && -n $binary_url ]] && die "give --binary or --binary-url, not both"
if $config_only; then
  [[ -f $unit_path && -f $id_file ]] || die "not installed: run install.sh without --config-only first"
  [[ -z $binary && -z $binary_url && -z $gpm_binary ]] || die "--config-only keeps the installed binaries"
else
  for v in ns infra node; do
    [[ -n ${!v} ]] || die "--$v is required"
    [[ ${!v} =~ $ident ]] || die "--$v may hold letters, digits, '.', '_' and '-' only"
  done
  [[ -f $here/$unit.service ]] || die "$here/$unit.service is missing: run install.sh from its directory"
  [[ -n $binary || -n $binary_url || -x $bin_path ]] || die "--binary or --binary-url is required"
  [[ -z $binary || -f $binary ]] || die "$binary is not a file"
  [[ -z $gpm_binary || -f $gpm_binary ]] || die "$gpm_binary is not a file"
fi
[[ -n $server || ! -f $server_file ]] || server=$(<"$server_file")
[[ -n $server ]] || die "--server is required"
server=${server%/}
# The write secrets the configuration reads from the environment, kept in
# the env file the unit reads.
write_vars=(AIO11Y_WRITE_PASSWORD AIO11Y_WRITE_TOKEN)
for v in "${write_vars[@]}"; do
  [[ ${!v:-} != *$'\n'* ]] || die "$v must be one line"
done
saved() { [[ -f $env_file ]] && grep -q "^$1=" "$env_file"; }

umask 077
work=$(mktemp -d)
staged_bin=$bin_path.new
staged_config=$config.new
staged_gpm=$gpm_path.new
trap 'rm -rf "$work"; rm -f "$staged_bin" "$staged_gpm" "$staged_config" "$env_file.new"' EXIT

# The token goes to curl in a header file so it is not in curl's arguments.
auth=()
if [[ -n ${AIO11Y_AUTH_TOKEN:-} ]]; then
  printf 'Authorization: Bearer %s\n' "$AIO11Y_AUTH_TOKEN" >"$work/auth"
  auth=(-H "@$work/auth")
fi
api() { curl --silent --show-error --fail --max-time 30 "${auth[@]}" "$@"; }

# 1. Register. A target registered before is registered again and keeps its
# id, the CB-Tumblebug node Uid.
if $config_only; then
  id=$(<"$id_file")
else
  body=$(printf '{"kind":"node","nsId":"%s","infraId":"%s","nodeId":"%s"}' "$ns" "$infra" "$node")
  resp=$(api -X POST -H 'Content-Type: application/json' --data-binary "$body" "$server/aio11y/targets") ||
    die "registering $ns/$infra/$node with $server failed"
  [[ $resp =~ \"id\":\"([^\"]*)\" ]] || die "registration answered no target id"
  id=${BASH_REMATCH[1]}
fi
[[ $id =~ $ident ]] || die "unexpected target id: $id"
echo "target $id"

# 2. Stage the binary and the configuration next to where they go, and check
# the configuration with the binary that will run it.
mkdir -p "$etc_dir" "$(dirname "$bin_path")" "$(dirname "$unit_path")"
chmod 0755 "$etc_dir"
run_bin=$bin_path
if [[ -n $binary ]]; then
  cp "$binary" "$staged_bin"
  run_bin=$staged_bin
elif [[ -n $binary_url ]]; then
  curl --silent --show-error --fail --location --max-time 600 -o "$staged_bin" "$binary_url" ||
    die "downloading $binary_url failed"
  run_bin=$staged_bin
fi
chmod 0755 "$run_bin"
if [[ -n $gpm_binary ]]; then
  cp "$gpm_binary" "$staged_gpm"
  chmod 0755 "$staged_gpm"
fi
api -o "$staged_config" "$server/aio11y/targets/$id/collectorConfig" ||
  die "fetching the collector configuration of $id failed"
chmod 0640 "$staged_config"
# The collector refuses an empty bearer token, so a configuration that reads
# AIO11Y_WRITE_TOKEN needs it given or saved. A saved one is read by the
# service only: validate, which checks no more than that it is set, gets a
# stand-in.
validate_env=()
if grep -q 'env:AIO11Y_WRITE_TOKEN' "$staged_config" && [[ -z ${AIO11Y_WRITE_TOKEN:-} ]]; then
  saved AIO11Y_WRITE_TOKEN ||
    die "the configuration of $id signs writes with AIO11Y_WRITE_TOKEN, which is neither set nor saved," \
      "and the collector does not start without it; nothing installed. Run again with AIO11Y_WRITE_TOKEN."
  validate_env=(AIO11Y_WRITE_TOKEN=saved)
fi
env "${validate_env[@]}" "$run_bin" validate --config "$staged_config" >&2 ||
  die "the collector configuration of $id does not validate; nothing installed"

# 3. Install. Renames, so a running collector never reads a half-written file.
if [[ $run_bin == "$staged_bin" ]]; then
  mv -f "$staged_bin" "$bin_path"
fi
if [[ -n $gpm_binary ]]; then
  mv -f "$staged_gpm" "$gpm_path"
fi
mv -f "$staged_config" "$config"
# A secret given replaces its saved line; one not given keeps it.
given=false
: >"$env_file.new"
for v in "${write_vars[@]}"; do
  if [[ -n ${!v:-} ]]; then
    given=true
    # systemd's EnvironmentFile reads a double-quoted value with \\ \" \$ \`
    # escaped.
    q=${!v}
    q=${q//\\/\\\\}
    q=${q//\"/\\\"}
    q=${q//\$/\\\$}
    q=${q//\`/\\\`}
    printf '%s="%s"\n' "$v" "$q" >>"$env_file.new"
  elif saved "$v"; then
    grep "^$v=" "$env_file" >>"$env_file.new"
  fi
done
unset q
if $given; then
  chmod 0600 "$env_file.new"
  mv -f "$env_file.new" "$env_file"
fi
if grep -q 'env:AIO11Y_WRITE_PASSWORD' "$config" && ! saved AIO11Y_WRITE_PASSWORD; then
  echo "warning: the configuration signs writes with AIO11Y_WRITE_PASSWORD, which is not set;" \
    "every write will be refused. Run again with AIO11Y_WRITE_PASSWORD." >&2
fi
if ! $config_only; then
  printf '%s\n' "$id" >"$id_file"
  printf '%s\n' "$server" >"$server_file"
  chmod 0644 "$id_file" "$server_file"
  install -m 0644 "$here/$unit.service" "$unit_path"
  systemctl daemon-reload
  systemctl enable "$unit"
fi

# 4. Start, or have a running collector read what changed. A configuration
# alone is reloaded in place (the unit's ExecReload sends SIGHUP): the
# collector keeps running and its queues, and collects on. A write secret is
# read from the env file at start only, so one given restarts it, as does an
# install, which may have replaced the binary.
if $config_only && ! $given && systemctl is-active --quiet "$unit"; then
  systemctl reload "$unit"
else
  systemctl restart "$unit"
fi
sleep "$settle"
if ! systemctl is-active --quiet "$unit"; then
  journalctl -u "$unit" -n 30 --no-pager >&2 || true
  die "$unit is not active"
fi
journalctl -u "$unit" -n 10 --no-pager || true
echo "$unit is active (target $id)"
