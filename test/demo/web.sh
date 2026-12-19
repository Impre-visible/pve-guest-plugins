# Prints a line on stdout and one on stderr every second. The HTML in the
# stdout line must be shown as text by the UI.
i=0
while true; do
    i=$((i + 1))
    echo "web line $i <b>not bold</b>"
    echo "web err $i" >&2
    sleep 1
done
