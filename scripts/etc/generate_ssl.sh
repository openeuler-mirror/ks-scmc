#!/bin/bash

cat << EOF > ca.conf
[req]
distinguished_name  = req_distinguished_name
req_extensions = v3_req

[req_distinguished_name]

[v3_req]
basicConstraints = CA:true
keyUsage = critical, keyCertSign, cRLSign
subjectKeyIdentifier    = hash
authorityKeyIdentifier  = keyid:always,issuer
EOF

# 需要将客户端访问服务端的IP或域名都加入'alt_name'配置中
cat << EOF > server.conf
[req]
distinguished_name  = req_distinguished_name
req_extensions     = v3_req

[req_distinguished_name]

[v3_req]
basicConstraints = CA:FALSE
keyUsage = nonRepudiation, digitalSignature, keyEncipherment
extendedKeyUsage = serverAuth
subjectAltName = @alt_names

[alt_names]
DNS.1 = "vip"
DNS.2 = "kssec1"
DNS.3 = "kssec2" 
DNS.4 = "kssec3"
DNS.5 = "kssec4"
DNS.6 = "localhost"
IP.1 = "127.0.0.1"
EOF

# 添加客户端配置文件
cat << EOF > client.conf
[req]
distinguished_name  = req_distinguished_name
req_extensions     = v3_req

[req_distinguished_name]

[v3_req]
basicConstraints = CA:FALSE
keyUsage = digitalSignature, keyEncipherment  # 客户端证书至少需要数字签名用途
extendedKeyUsage = clientAuth  # 明确指定用于客户端认证
EOF


# 证书签发者的信息 根据情况修改; 不要改SUBJECT
COUNTRY_NAME=CN
STATE=Hunan
LOCALITY=Changsha
ORGNAIZATION="KylinSec, Ltd"
COMMON_NAME="Common Name"
EMAIL="NA"
SUBJECT="/C=${COUNTRY_NAME}/ST=${STATE}/L=${LOCALITY}/O=${ORGNAIZATION}/CN=${COMMON_NAME}/emailAddress=${EMAIL}"

# 服务端和客户端的Common Name最好和CA证书的是不同的，否则SSL handshake很可能会报错

COMMON_NAME="KS SCMC SERVER"
SUB_SRV="/C=${COUNTRY_NAME}/ST=${STATE}/L=${LOCALITY}/O=${ORGNAIZATION}/CN=${COMMON_NAME}/emailAddress=${EMAIL}"

COMMON_NAME="KS SCMC CLIENT"
SUB_CLI="/C=${COUNTRY_NAME}/ST=${STATE}/L=${LOCALITY}/O=${ORGNAIZATION}/CN=${COMMON_NAME}/emailAddress=${EMAIL}"

BITS=2048   # RSA位数
DAYS=3650   # 证书有效天数

ca() {
    echo "生成CA证书..."
    openssl req -x509 -new -newkey rsa:${BITS} -nodes -keyout ca.key -out ca.pem \
        -subj "${SUBJECT}" -config ca.conf -days ${DAYS} -extensions v3_req
}

server() {
	echo "生成服务器证书..."
	openssl genrsa -out server.key.rsa ${BITS}
	openssl pkcs8 -topk8 -in server.key.rsa -out server.key -nocrypt
	openssl req -new -key server.key -out server.csr -config server.conf -subj "${SUB_SRV}"
	openssl x509 -req -CA ca.pem -CAkey ca.key -CAcreateserial -in server.csr \
  		-out server.pem -extensions v3_req -extfile server.conf -days ${DAYS}
}

client() {
	echo "生成客户端证书"
	openssl genrsa -out client.key.rsa ${BITS}
	openssl pkcs8 -topk8 -in client.key.rsa -out client.key -nocrypt
	openssl req -new -key client.key -out client.csr -subj "${SUB_CLI}"
	openssl x509 -req -CA ca.pem -CAkey ca.key -CAcreateserial -in client.csr \
  		-out client.pem -extensions v3_req -extfile client.conf -days ${DAYS}
}

ca
server
client

rm -f server.key.rsa server.csr client.key.rsa client.csr
