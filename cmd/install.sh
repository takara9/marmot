#!/bin/bash

BINDIR=.
DISTDIR=/usr/local/marmot
SERVER_EXE=marmotd
CLIENT_CMD=mactl
CLIENT_SSH_ALIAS=mactl-ssh
CLIENT_CONFIG=config_marmot
ADMIN_CMD=maadm

# 既存インストールの有無(後続の HTTPS 自動有効化の判定に使う)
EXISTING_INSTALL=0
if [ -f /etc/systemd/system/marmot.service ] || [ -f /lib/systemd/system/marmot.service ] || [ -f /usr/lib/systemd/system/marmot.service ]; then
	EXISTING_INSTALL=1
fi

rm -fr ${DISTDIR}
mkdir ${DISTDIR}
install -m 0755 ${BINDIR}/${SERVER_EXE} ${DISTDIR}

rm -f /etc/systemd/system/marmot.service
HOSTNAME=`hostname`
sed -i s%XXXHOSTXXXX%${HOSTNAME}% ${BINDIR}/marmot.service
install -m 0644 ${BINDIR}/marmot.service /etc/systemd/system

rm -f /usr/local/bin/${CLIENT_CMD}
install -m 0755 ${BINDIR}/${CLIENT_CMD} /usr/local/bin
rm -f /usr/local/bin/${CLIENT_SSH_ALIAS}
ln -s /usr/local/bin/${CLIENT_CMD} /usr/local/bin/${CLIENT_SSH_ALIAS}
rm -f /usr/local/bin/${ADMIN_CMD}
install -m 0755 ${BINDIR}/${ADMIN_CMD} /usr/local/bin
install -m 0644 ${BINDIR}/${CLIENT_CONFIG} ${HOME}/.${CLIENT_CONFIG}

# TLS 証明書の生成
CERT_DIR="/etc/marmot/certs"
TLS_CERT_FILE="${CERT_DIR}/server.crt"
TLS_KEY_FILE="${CERT_DIR}/server.key"

mkdir -p "${CERT_DIR}"
chmod 700 "${CERT_DIR}"

# 証明書とキーが存在しない場合のみ、自己署名証明書を生成する(再インストール時は既存の証明書を再利用)
# 旧インストーラーが生成した SAN なしの自己署名証明書(O=Marmot)は、検証ありのクライアントが使えないため再生成する。利用者が用意した証明書は対象外。
TLS_REGENERATE=0
if [ -f "${TLS_CERT_FILE}" ] && [ -f "${TLS_KEY_FILE}" ]; then
	CERT_TEXT="$(openssl x509 -in "${TLS_CERT_FILE}" -noout -subject -issuer -ext subjectAltName 2>/dev/null || true)"
	CERT_SUBJECT="$(openssl x509 -in "${TLS_CERT_FILE}" -noout -subject 2>/dev/null | sed 's/^subject= *//')"
	CERT_ISSUER="$(openssl x509 -in "${TLS_CERT_FILE}" -noout -issuer 2>/dev/null | sed 's/^issuer= *//')"
	if [ -n "${CERT_SUBJECT}" ] && [ "${CERT_SUBJECT}" = "${CERT_ISSUER}" ] && echo "${CERT_SUBJECT}" | grep -q 'O *= *Marmot' \
		&& ! echo "${CERT_TEXT}" | grep -q 'IP Address:'; then
		TLS_REGENERATE=1
	fi
fi

if [ ! -f "${TLS_CERT_FILE}" ] || [ ! -f "${TLS_KEY_FILE}" ] || [ "${TLS_REGENERATE}" = "1" ]; then
	rm -f "${TLS_CERT_FILE}" "${TLS_KEY_FILE}"

	HOSTNAME="$(hostname)"
	CERT_HOST_IP="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for (i = 1; i <= NF; i++) if ($i == "src") print $(i + 1)}' | head -n1)"
	# 検証ありで接続するクライアントのため、ホスト名とIPアドレスを SAN に含める
	TLS_SAN="DNS:${HOSTNAME},DNS:localhost,IP:127.0.0.1"
	if [ -n "${CERT_HOST_IP}" ]; then
		TLS_SAN="${TLS_SAN},IP:${CERT_HOST_IP}"
	fi
	# underlay に使う NIC がデフォルトルートの NIC と異なる場合に備え、ホストの全グローバル IPv4 アドレスを SAN に含める
	for HOST_ADDR in $(ip -4 -o addr show scope global 2>/dev/null | awk '{split($4, a, "/"); print a[1]}'); do
		case ",${TLS_SAN}," in
			*",IP:${HOST_ADDR},"*) ;;
			*) TLS_SAN="${TLS_SAN},IP:${HOST_ADDR}" ;;
		esac
	done

	openssl req -x509 -newkey rsa:2048 -nodes -keyout "${TLS_KEY_FILE}" -out "${TLS_CERT_FILE}" \
		-days 3650 -subj "/CN=${HOSTNAME}/O=Marmot/C=JP" \
		-addext "subjectAltName=${TLS_SAN}" >/dev/null 2>&1
fi

chmod 600 "${TLS_KEY_FILE}"
chmod 644 "${TLS_CERT_FILE}"

# marmotd.json の証明書パスが未設定の場合のみ設定し、API を HTTPS で待ち受ける。利用者が設定した値は上書きしない。
# 既存インストールでは、稼働済み MKE の mke-lb-controller が HTTP の接続 URL を固定で持つため、自動で HTTPS 化しない。
if [ "${EXISTING_INSTALL}" = "0" ] && [ -f /etc/marmot/marmotd.json ]; then
	sed -i -E "s#(\"tls_cert_file\": *)\"\"#\1\"${TLS_CERT_FILE}\"#" /etc/marmot/marmotd.json
	sed -i -E "s#(\"tls_key_file\": *)\"\"#\1\"${TLS_KEY_FILE}\"#" /etc/marmot/marmotd.json
fi

# admin の初期パスワードを、初回インストール時のみランダムな8文字で設定する。
# admin ユーザーは marmotd の初回起動時に作成されるため、パスワードをファイルで引き渡し、marmotd が使用後に削除する。
# etcd に既存ユーザーがある場合は admin が作成済みのため生成しない(etcdctl で確認できない場合は生成する)。
INITIAL_ADMIN_PASSWORD_FILE="/etc/marmot/initial-admin-password"
INITIAL_ADMIN_PASSWORD=""
ETCD_URL="$(sed -n -E 's/.*"etcd_url": *"([^"]*)".*/\1/p' "/etc/marmot/marmotd.json" 2>/dev/null | head -n1)"
ETCD_URL="${ETCD_URL:-http://127.0.0.1:2379}"
EXISTING_USERS=""
if command -v etcdctl >/dev/null 2>&1; then
	EXISTING_USERS="$(ETCDCTL_API=3 etcdctl --endpoints="${ETCD_URL}" --command-timeout=5s get --prefix /marmot/user/ --keys-only 2>/dev/null | grep '^/marmot/user/' || true)"
fi
if [ -z "${EXISTING_USERS}" ]; then
	# 読み間違えやすい文字(0,1,I,O,l)は除く
	INITIAL_ADMIN_PASSWORD="$(LC_ALL=C tr -dc 'A-HJ-NP-Za-km-z2-9' </dev/urandom | head -c 8 || true)"
	if [ "${#INITIAL_ADMIN_PASSWORD}" -eq 8 ]; then
		(umask 077; printf '%s\n' "${INITIAL_ADMIN_PASSWORD}" > "${INITIAL_ADMIN_PASSWORD_FILE}")
	else
		INITIAL_ADMIN_PASSWORD=""
		echo "warning: failed to generate the initial admin password; the default password will be used" >&2
	fi
fi

# OVN/OVS サービスを有効化して起動する（存在するユニットのみ対象）
enable_and_start_if_exists() {
	unit_name="$1"
	if systemctl list-unit-files | grep -q "^${unit_name}\\.service"; then
		systemctl enable "${unit_name}.service" || true
		systemctl start "${unit_name}.service" || true
	fi
}

# OVS 基盤
enable_and_start_if_exists openvswitch-switch
enable_and_start_if_exists ovsdb-server
enable_and_start_if_exists ovs-vswitchd

# OVN 制御プレーン/データプレーン
enable_and_start_if_exists ovn-central
enable_and_start_if_exists ovn-northd
enable_and_start_if_exists ovn-controller
enable_and_start_if_exists ovn-host

systemctl daemon-reload
systemctl enable marmot
systemctl start marmot

if [ -n "${INITIAL_ADMIN_PASSWORD}" ]; then
	echo "============================================================"
	echo " 管理者ユーザー admin の初期パスワード: ${INITIAL_ADMIN_PASSWORD}"
	echo " このパスワードは再表示されません。必ず控えてください。"
	echo " 初回ログイン時にパスワードの変更が必要です。"
	echo "============================================================"
fi
