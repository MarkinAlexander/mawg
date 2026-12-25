#!/bin/sh

case "$1" in
  start)
    # pidfile в персистентном /opt/var/run переживает ребут: попавший
    # туда чужой pid заставляет start-stop-daemon молча не стартовать
    p=$(cat /opt/var/run/mawg.pid 2>/dev/null)
    if [ -n "$p" ] && ! grep -q mawg /proc/$p/cmdline 2>/dev/null; then
      rm -f /opt/var/run/mawg.pid
    fi
    # каталог бэкапов бывает симлинком в RAM (/tmp чистится при загрузке):
    # на висячем симлинке mkdir внутри mawg падает и он не стартует
    t=$(readlink /opt/etc/mawg/backups 2>/dev/null)
    [ -n "$t" ] && mkdir -p "$t"
    start-stop-daemon -S -b -m -p /opt/var/run/mawg.pid -x /opt/bin/mawg -- -base /opt/etc/mawg
    ;;
  stop)
    start-stop-daemon -K -p /opt/var/run/mawg.pid -x /opt/bin/mawg
    ;;
  restart)
    "$0" stop
    sleep 1
    "$0" start
    ;;
  status)
    if [ -f /opt/var/run/mawg.pid ] && kill -0 "$(cat /opt/var/run/mawg.pid)" 2>/dev/null; then
      echo running
    else
      echo stopped
    fi
    ;;
  *)
    echo "Usage: $0 {start|stop|restart|status}"
    ;;
esac
