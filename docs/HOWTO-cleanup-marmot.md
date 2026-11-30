# Marmot の アンインストールとクリーンナップ方法


## marmot のオブジェクトの削除

```bash
## 以下ので残存が無いこと、存在しれば、mactl delete OBJ OBJ-NAME で削除する
mactl get server
mactl get net
mactl get vol -a
mactl get image
```


## Marmot および、関連ソフトの削除

```bash
apt remove -y marmot
apt purge -y marmot

apt remove -y etcd
apt purge -y etcd

apt autoremove

## 残っているものがあれば削除
(cd /var/lib/marmot && rm -fr -- *)

## 存在しないことを確かめる
cd /etc/marmot

## etcd データを削除
cd /var/lib/etcd
rm -fr default

## marmot クライアントの情報削除
cd /root
rm .marmot
rm .marmot-token

## mactl コマンドを利用したことのあるユーザーで実施
cd /home/ubuntu
rm .marmot
rm .marmot-token
```

