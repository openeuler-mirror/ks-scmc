#!/bin/bash

cat << EOF > ca.conf
[req]
distinguished_name  = req_distinguished_name
req_extensions = v3_req

[req_distinguished_name]

[v3_req]
basicConstraints = CA:true
keyUsage = critical, keyCertSign, cRLSign
