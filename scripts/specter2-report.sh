#!/usr/bin/env bash
# Compare the embedding graph of two Lacuna databases (docs/embeddings.md §4): edge counts, hubness,
# momentum, the "Quantum gravity" movement list (review I4) and random edge samples for inspection.
#   scripts/specter2-report.sh <before.db> <after.db>
set -euo pipefail
before="$1"
after="$2"
q() { sqlite3 -separator ' | ' "$1" "$2"; }

for side in before after; do
  db="$before"
  [ "$side" = after ] && db="$after"
  echo "## $side: $(q "$db" "SELECT value FROM meta WHERE key = 'link.edge_model'")"
  echo
  echo "edges (type/origin): $(q "$db" "SELECT group_concat(type || '/' || origin || ' ' || n, ', ') FROM (SELECT type, origin, COUNT(*) n FROM edges GROUP BY 1, 2)")"
  echo
  echo "items with an embedding edge: $(q "$db" "SELECT COUNT(DISTINCT src) FROM edges WHERE origin = 'embed' AND src IN (SELECT id FROM items)") of $(q "$db" "SELECT COUNT(*) FROM items")"
  echo
  echo "max item in-degree per problem (embed): $(q "$db" "SELECT MAX(n) FROM (SELECT COUNT(*) n FROM edges WHERE origin = 'embed' AND src IN (SELECT id FROM items) GROUP BY dst)"); max related degree: $(q "$db" "SELECT MAX(n) FROM (SELECT x, COUNT(*) n FROM (SELECT src x FROM edges WHERE type = 'related' AND origin = 'embed' UNION ALL SELECT dst FROM edges WHERE type = 'related' AND origin = 'embed') GROUP BY x)")"
  echo
  echo "scores: $(q "$db" "SELECT group_concat(scorer || ' max ' || round(mx, 2) || ' (' || n || ' rows)', ', ') FROM (SELECT scorer, MAX(value) mx, COUNT(*) n FROM scores WHERE owner_kind = 'problem' AND scorer IN ('pagerank', 'momentum_7d', 'momentum_30d') GROUP BY scorer)")"
  echo
  echo "top problems by linked items (embed):"
  echo
  q "$db" "SELECT '- ' || COUNT(*) || ' ' || substr(p.title, 1, 80) || ' (' || p.id || ')' FROM edges e JOIN problems p ON p.id = e.dst
           WHERE e.origin = 'embed' AND e.src IN (SELECT id FROM items) GROUP BY e.dst ORDER BY COUNT(*) DESC LIMIT 8"
  echo
  qg="$(q "$db" "SELECT id FROM problems WHERE title = 'Quantum gravity' ORDER BY id LIMIT 1")"
  echo "movement of '$qg' (Quantum gravity):"
  echo
  if [ -n "$qg" ]; then
    q "$db" "SELECT '- ' || e.type || '/' || e.origin || ' ' || printf('%.3f', e.weight) || ' ' || substr(i.title, 1, 110)
             FROM edges e JOIN items i ON i.id = e.src WHERE e.dst = '$qg' ORDER BY e.weight DESC LIMIT 25"
  fi
  echo
  for t in addresses mentions; do
    echo "random $t/embed edges (cos, paper => problem):"
    echo
    q "$db" "SELECT '- ' || printf('%.3f', e.weight) || ' ' || substr(replace(i.title, char(10), ' '), 1, 100) || ' => ' || substr(replace(p.title, char(10), ' '), 1, 70) || ': ' || substr(replace(p.statement, char(10), ' '), 1, 90)
             FROM edges e JOIN items i ON i.id = e.src JOIN problems p ON p.id = e.dst
             WHERE e.origin = 'embed' AND e.type = '$t' AND i.kind = 'paper' ORDER BY random() LIMIT 40"
    echo
  done
  echo "random related/embed edges:"
  echo
  q "$db" "SELECT '- ' || printf('%.3f', e.weight) || ' ' || substr(a.title, 1, 70) || ' <=> ' || substr(b.title, 1, 70)
           FROM edges e JOIN problems a ON a.id = e.src JOIN problems b ON b.id = e.dst
           WHERE e.origin = 'embed' AND e.type = 'related' ORDER BY random() LIMIT 25"
  echo
done
