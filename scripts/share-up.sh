#!/usr/bin/env bash
# Browser entry stays on controls: 127.0.0.1:8086 and 127.0.0.1:8443.
# Share listens on 127.0.0.1:8091. Controls forwards share routes there.
# OxiCloud stays on 127.0.0.1:18086. Unzip stays on 127.0.0.1:8090.
exec bash "$(cd "$(dirname "$0")" && pwd)/controls-up.sh" start
