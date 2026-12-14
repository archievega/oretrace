#!/bin/sh
set -eu
umask 022
cd "$(dirname "$0")"
exec /usr/bin/clang -O2 -Wall -Wextra -Werror -framework Security -framework CoreFoundation -framework SystemConfiguration utun.c -o ../../oretrace-utun
