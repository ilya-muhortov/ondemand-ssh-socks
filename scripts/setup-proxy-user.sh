#!/usr/bin/env bash
# Run as root on the SSH server. Paste one OpenSSH public key or redirect a .pub file.
set -euo pipefail

fail() { printf '%s\n' "$*" >&2; exit 1; }

user=proxy-user
account_home=/home/proxy-user
account_comment="SSH proxy account (ondemand-ssh-socks)"
dropin=/etc/ssh/sshd_config.d/00-ondemand-proxy-user.conf
keys=$account_home/.ssh/authorized_keys

(( EUID == 0 )) || fail "Run as root, e.g. sudo bash $0"
[[ -x /usr/sbin/sshd && -x /usr/sbin/nologin ]] || fail "Install openssh-server first."

read_key_input() {
    if [[ -t 0 ]]; then
        local line
        IFS= read -r -p 'Введите публичный ключ: ' line || return 1
        printf '%s\n' "$line"
    else
        cat
    fi
}

# Accept a plain .pub line. Discard its comment and reject supplied key options.
pubkey=$(read_key_input | awk 'NF {
    if (++count > 1 || NF < 2 || $1 !~ /^(ssh-|ecdsa-|sk-)/) exit 1
    print $1, $2
} END { if (count != 1) exit 1 }') || fail "Expected one OpenSSH public key."
ssh-keygen -lf /dev/stdin <<< "$pubkey" >/dev/null || fail "Invalid OpenSSH public key."
entry="restrict,port-forwarding,command=\"/usr/sbin/nologin\" $pubkey"

exec 9>/run/ondemand-proxy-user.lock
flock -x 9
if account=$(getent passwd "$user"); then
    IFS=: read -r _ _ uid _ comment home_dir shell <<< "$account"
    [[ $uid != 0 && $comment == "$account_comment" && $home_dir == "$account_home" && $shell == /usr/sbin/nologin ]] ||
        fail "Existing $user is not the account managed by this script."
elif [[ -e $account_home || -L $account_home ]]; then
    fail "Home directory $account_home is already in use."
fi

umask 077
main_config=$(realpath -e /etc/ssh/sshd_config)
# Keep the candidate and the rollback copy on the same filesystem as sshd_config.
work=$(mktemp -d -- "$(dirname "$main_config")/.ondemand-ssh.XXXXXXXX")
new_config=false
restore_main=false
key_tmp=
cleanup() {
    if [[ $restore_main == true ]]; then mv -fT -- "$work/original" "$main_config"; fi
    if [[ $new_config == true ]]; then rm -f -- "$dropin"; fi
    if [[ -n $key_tmp ]]; then rm -f -- "$key_tmp"; fi
    rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

cat > "$work/sshd.conf" <<'CONFIG'
Match User proxy-user
    AuthenticationMethods publickey
    PubkeyAuthentication yes
    AuthorizedKeysFile .ssh/authorized_keys
    MaxSessions 0
    AllowTcpForwarding local
    AllowStreamLocalForwarding no
    AllowAgentForwarding no
    PermitTunnel no
    PermitTTY no
    PermitUserRC no
    X11Forwarding no
CONFIG

if [[ -e $dropin || -L $dropin ]]; then
    cmp -s "$work/sshd.conf" "$dropin" || fail "Refusing to overwrite an existing SSH configuration at $dropin."
else
    [[ -d ${dropin%/*} ]] || install -d -m 0755 "${dropin%/*}"
    install -m 0644 "$work/sshd.conf" "$dropin"
    new_config=true
fi
effective_config() {
    /usr/sbin/sshd -T -f "$1" -C "user=$user,host=localhost,addr=127.0.0.1" |
        LC_ALL=C awk 'NF { $1=tolower($1); print }'
}

first_mismatch() {
    local option value
    while read -r option value; do
        [[ $option == Match ]] && continue
        if ! grep -Fqx "${option,,} $value" <<< "$effective"; then
            printf '%s %s\n' "${option,,}" "$value"
            return
        fi
    done < "$work/sshd.conf"
}

/usr/sbin/sshd -t -f "$main_config"
effective=$(effective_config "$main_config")
expected=$(first_mismatch)
if [[ -n $expected ]]; then
    # Some installations don't read sshd_config.d, or include it inside a Match.
    # Appending preserves the precedence of the administrator's existing rules.
    cp --preserve=all -- "$main_config" "$work/candidate"
    printf '\nMatch User %s\n    Include %s\n' "$user" "$dropin" >> "$work/candidate"
    /usr/sbin/sshd -t -f "$work/candidate"
    effective=$(effective_config "$work/candidate")
    expected=$(first_mismatch)
    if [[ -n $expected ]]; then
        actual=$(awk -v key="${expected%% *}" '$1 == key' <<< "$effective")
        [[ -n $actual ]] || fail "Cannot verify '$expected' for $user: sshd -T did not report '${expected%% *}'."
        fail "Conflicting sshd policy for $user. Expected '$expected', got '$actual'. Check earlier Match rules in $main_config and its includes."
    fi
fi
grep -Fqx 'disableforwarding no' <<< "$effective" || fail "sshd disables all forwarding for $user."
if [[ -f $work/candidate ]]; then
    cp --preserve=all -- "$main_config" "$work/original"
    restore_main=true
    mv -fT -- "$work/candidate" "$main_config"
fi
service ssh reload
restore_main=false
new_config=false

if ! id "$user" >/dev/null 2>&1; then
    useradd --system --user-group --no-create-home --home-dir "$account_home" \
        --shell /usr/sbin/nologin --comment "$account_comment" "$user"
fi
# Root manages the key list. sshd reads it with the account's permissions.
install -d -o root -g root -m 0755 "$account_home" "$account_home/.ssh"
if [[ ! -f $keys ]] || ! grep -Fqx -- "$entry" "$keys"; then
    key_tmp=$(mktemp "$account_home/.ssh/.authorized_keys.XXXXXXXX")
    if [[ -s $keys ]]; then
        awk '{print}' "$keys" > "$key_tmp"
    fi
    printf '%s\n' "$entry" >> "$key_tmp"
    chmod 0644 "$key_tmp"
    mv -T -- "$key_tmp" "$keys"
    key_tmp=
fi
printf 'Ready. Set SSH_USER=%s in the proxy client.\n' "$user"
