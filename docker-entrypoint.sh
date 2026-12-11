#!/bin/sh
# オンプレミス配備用のエントリポイント: backrest を常に /userdata マウントディレクトリの所有者として実行する。
# これにより、バックアップフックが書き出す dump、restic スナップショットに記録される uid/gid、/restore への
# リストア出力ファイルの所有者がすべてホスト側のデプロイユーザーと一致し、ホスト側に root 所有のファイルが生まれず、
# restore.sh も sudo なしで動く。
# uid/gid と docker.sock のグループ GID はいずれも起動時に自動検出する: 顧客サーバーごとに
# デプロイユーザーの uid が異なるため、docker-compose.yml でサーバーごとに設定する必要はない。
set -eu

TARGET_UID="$(stat -c %u /userdata)"
TARGET_GID="$(stat -c %g /userdata)"
# フックスクリプト内の docker compose exec は docker.sock へのアクセスが必要なので、そのグループを
# 補助グループとして付与する。
DOCKER_GID="$(stat -c %g /var/run/docker.sock)"

# 権限を落とした後の uid には passwd エントリがなく、HOME は読めない /root のままになるため、
# /tmp（ホストからマウントされ書き込み可能）を指すようにし、ssh などのツールが一時状態を置けるようにする。
export HOME=/tmp

# TARGET_UID/GID はホストの /userdata の所有者から取った任意の数値だが、コンテナイメージの
# /etc/passwd には root(0) と backrest(1002) の 2 アカウントしか焼き込まれておらず、顧客サーバーの
# デプロイユーザーの uid はまちまちなので、どちらにも一致しない可能性が高い。大半のツールは上の $HOME だけで
# 正常に動くが、OpenSSH クライアントは例外: 起動時に自分で getpwuid(現在の uid) を呼んで
# 「現在のユーザー」を解決し、エントリが見つからないとそのまま fatal で終了する（"No user exists for uid
# N"）。$HOME の影響は受けない。このため、こうしたサーバーでは restic の sftp リポジトリで必ず
# "server unexpectedly closed connection: unexpected EOF" が発生する（実際はローカルの ssh
# 子プロセスが即座に終了しているだけで、リモートサーバーの問題ではない）。ここではまだ root なので /etc/passwd・
# /etc/group に書き込めるため、動的アカウントを 1 件追加してこの種の問題をまとめて塞ぐ。サーバーごとに
# uid がたまたま 0 や 1002 と一致するかを気にする必要がなくなる。
if ! getent passwd "$TARGET_UID" >/dev/null 2>&1; then
  echo "backrest-runtime:x:${TARGET_UID}:${TARGET_GID}:backrest runtime user:/tmp:/sbin/nologin" >> /etc/passwd
fi
if ! getent group "$TARGET_GID" >/dev/null 2>&1; then
  echo "backrest-runtime:x:${TARGET_GID}:" >> /etc/group
fi

# restic のキャッシュディレクトリには、現在の実行ユーザー以外が所有するファイルが残っている場合がある: 85c9a12 より前に root で
# 実行していた頃に書かれたキャッシュや、/userdata の所有者が変わる前の旧 uid が書いたもの。権限を落とした後は
# DAC_OVERRIDE がないため、restic がこれらのキャッシュを削除・変更・新規作成すると permission denied になり、prune が
# repack 段階で Fatal になる。まだ root のうちに、所有者が正しくないファイルをまとめて戻しておく。
# 対象は所有者が正しくないファイルだけに絞り、起動のたびにキャッシュ全体（数十 GB になりうる）を走査して変更するのを避ける。
# /userdata（バックアップフックの dump 出力先）も同じ理由で対象にする: root 実行時代に書かれた dump が残っていると、
# フックが rm / 上書き / rsync --delete できず、バックアップ全体が中止される。
# ただし /userdata/opensearch/snapshots は除外する: ここはフックの dump ではなく、opensearch-node コンテナが
# 自分の uid（1000）で直接読み書きするスナップショットリポジトリ（ホストの同じディレクトリを /mnt/snapshots として
# マウントしている）。ここまで chown すると、次回のスナップショットで OpenSearch が既存のディレクトリに書き込めず、
# AccessDeniedException で HTTP 500 になりバックアップ全体が中止される。backrest 側はこのディレクトリを
# 読むだけなので（DAC_READ_SEARCH で足りる）、所有者を揃える必要はない。
CACHE_DIR="${XDG_CACHE_HOME:-/cache}"
OPENSEARCH_SNAPSHOT_DIR=/userdata/opensearch/snapshots
for DIR in "$CACHE_DIR" /userdata; do
  if [ -d "$DIR" ]; then
    find "$DIR" -path "$OPENSEARCH_SNAPSHOT_DIR" -prune -o \
      \( ! -user "$TARGET_UID" -o ! -group "$TARGET_GID" \) \
      -exec chown -h "$TARGET_UID:$TARGET_GID" {} +
  fi
done

# /restore（WebUI の「パスに復元」の既定の出力先。ホストの ./restore-userdata）も、ディレクトリ自体の所有者を
# 実行ユーザーに揃える。権限を落とした後は DAC_OVERRIDE がないため、/restore の所有者が実行ユーザーと異なり
# パーミッションが 755 だと、restic は出力先を作れず「cannot create target directory: mkdir
# /restore/<タイムスタンプ>: permission denied」でリストアが失敗する。uid 0 で動いている場合も同じ
# （/userdata が root 所有の古い環境では TARGET_UID=0 になるが、DAC_OVERRIDE がないので他人のディレクトリには
# 書き込めない）。実例: /userdata が root 所有の環境で、ホスト側で ./restore-userdata をデプロイユーザーに
# chown した後、「パスに復元」が毎回失敗するようになった。
# 上のキャッシュ・/userdata と違い、再帰はしない:
#   - リストアのたびに /restore/<タイムスタンプ> を新しく作るので、書き込めればよいのは /restore 直下だけ。
#   - 配下には過去にエクスポートしたデータ（100GB を超えることがある）が残っていることがあり、restic が
#     スナップショットどおりに復元した所有者を起動のたびに書き換えるべきではない。
# 所有者がすでに一致していれば何もしない（INSTALL.md どおりに作られた環境では常に一致する）。/restore が
# マウントされていない・読み取り専用などで変更できない場合も、バックアップ機能まで止めないよう警告だけにする。
RESTORE_DIR=/restore
if [ -d "$RESTORE_DIR" ] && [ "$(stat -c %u:%g "$RESTORE_DIR")" != "$TARGET_UID:$TARGET_GID" ]; then
  chown "$TARGET_UID:$TARGET_GID" "$RESTORE_DIR" \
    || echo "entrypoint: WARN cannot chown $RESTORE_DIR to ${TARGET_UID}:${TARGET_GID}; restore to $RESTORE_DIR may fail with permission denied" >&2
fi

echo "entrypoint: run as ${TARGET_UID}:${TARGET_GID} (owner of /userdata), docker gid ${DOCKER_GID}"
# マウントされたファイルの一部（license-agent が書く実行時状態など）は、そのコンテナ内に
# 焼き込まれた固定 uid が所有者で、デプロイユーザーではなく、パーミッションも 0600 のため、権限を落とした通常の身元では読めず、
# backup-files.sh の rsync が失敗してスナップショット全体が中断される。
# DAC_READ_SEARCH は残す: 「読み取り」の権限チェックだけを回避し、書き込み・chmod・chown は含まないので、
# このファイル冒頭で述べた root 所有の dump は依然として生まれない（比較対象は全体を root で
# 動かす方式で、backrest リポジトリの 85c9a12 より前はそうしていた。そのためリストア時に zookeeper の
# rsync -a が Operation not permitted を出す、license-agent が所有者不一致で秘密鍵の chmod に
# 失敗してクラッシュ・再起動を繰り返す、といった問題に遭遇し、現在の降格方式に切り替えた。gbase_onprem_deploy_config
# の 596921a/e8d43dc を参照）。
# さらに CHOWN + FOWNER も残す: restic restore では、復元したファイルの所有者・パーミッション・
# タイムスタンプをスナップショットに記録された元の値（各サービス固有の uid で、TARGET_UID と同じとは限らない）に戻す必要があり、
# chown には CHOWN が要る。chown した後はファイルが現在のプロセスの所有ではなくなるため、続くパーミッション・
# タイムスタンプの復元には FOWNER が要る（実測: CHOWN だけを付けた場合、chown 自体は成功するがタイムスタンプの復元で
# "operation not permitted" となり、restic は結局全体として失敗する）。この 2 つの capability が影響するのは
# 「所有者の変更／自分が所有しないファイルの属性変更」だけで、DAC_OVERRIDE は含まないため、依然として
# 通常の読み書き権限チェックは回避できない。これらの capability を使うには、docker-compose.yml でこの
# サービスに cap_add: [DAC_READ_SEARCH, CHOWN, FOWNER] を付ける必要がある。付けないと下の bounding-set
# に追加できない（setpriv がエラーで終了し、コンテナが起動しない）。
exec setpriv \
  --reuid "$TARGET_UID" --regid "$TARGET_GID" --groups "$DOCKER_GID" \
  --bounding-set=-all,+dac_read_search,+chown,+fowner \
  --inh-caps=-all,+dac_read_search,+chown,+fowner \
  --ambient-caps=-all,+dac_read_search,+chown,+fowner \
  --no-new-privs \
  /docker-entrypoint "$@"
