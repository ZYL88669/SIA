#!/bin/sh
[ -z "$IPKG_INSTROOT" ] || exit 0
/etc/init.d/sia stop >/dev/null 2>&1 || :
/etc/init.d/sia disable >/dev/null 2>&1 || :
exit 0
