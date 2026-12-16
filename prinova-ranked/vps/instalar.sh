#!/usr/bin/env bash
# Prinova Ranked — instalador para el VPS (Ubuntu 22.04/24.04). Va aparte de SmashNet: no lo toca.
# Uso (como root):
#   bash instalar.sh DIRECCION_WEB TU_USUARIO_DE_DISCORD
#   ej.: bash instalar.sh http://66.55.64.157:8080 miusuario
# Se puede volver a ejecutar para actualizar: conserva jugadores, partidas y claves de Discord.
set -euo pipefail

REPO_RAW="https://raw.githubusercontent.com/lofyisback-web/citron-nextendo-android/prinova"
BIN_URL="$REPO_RAW/prinova-ranked/vps/prinova-ranked-linux"
ENV_FILE=/etc/prinova/prinova.env

if [[ $EUID -ne 0 ]]; then echo "Ejecuta esto como root."; exit 1; fi
if [[ $# -lt 2 ]]; then echo "Uso: bash instalar.sh DIRECCION_WEB TU_USUARIO_DE_DISCORD   (ej.: http://66.55.64.157:8080 miusuario)"; exit 1; fi
URL="${1%/}"; ADMINS="$2"
[[ "$URL" =~ ^https?://[^/]+$ ]] || { echo "La dirección debe ser tipo http://IP:8080 o https://dominio (sin nada después)."; exit 1; }
[[ "$ADMINS" =~ ^[A-Za-z0-9_.,-]+$ ]] || { echo "El usuario de Discord solo puede tener letras, números, punto y guion bajo."; exit 1; }

# Puerto: el de la URL si lo lleva; si no, 8080 (80 y 443 son de SmashNet).
PORT=8080
if [[ "$URL" =~ :([0-9]+)$ ]]; then PORT="${BASH_REMATCH[1]}"; fi
if [[ "$PORT" == "80" || "$PORT" == "443" ]]; then echo "Los puertos 80 y 443 los usa SmashNet. Usa otro, por ejemplo 8080."; exit 1; fi

echo "==> Descargando Prinova Ranked"
install -d -m 755 /opt/prinova
curl -fsSL "$BIN_URL" -o /opt/prinova/prinova-ranked.new
chmod 755 /opt/prinova/prinova-ranked.new
mv -f /opt/prinova/prinova-ranked.new /opt/prinova/prinova-ranked

echo "==> Usuario y carpeta de datos"
id prinova >/dev/null 2>&1 || useradd --system --home /var/lib/prinova --shell /usr/sbin/nologin prinova
install -d -o prinova -g prinova -m 750 /var/lib/prinova

install -d -m 750 /etc/prinova
if [[ ! -s "$ENV_FILE" ]]; then
  echo
  echo "==> Claves de tu app de Discord (portal de desarrolladores → tu app → OAuth2)"
  read -r -p "   Client ID: " CID < /dev/tty
  read -r -s -p "   Client Secret (no se ve al escribir/pegar): " CSEC < /dev/tty; echo
  [[ "$CID" =~ ^[0-9]{15,25}$ ]] || { echo "El Client ID son solo números. Revísalo y vuelve a ejecutar."; exit 1; }
  [[ -n "$CSEC" ]] || { echo "Falta el Client Secret."; exit 1; }
  umask 077
  printf 'DISCORD_CLIENT_ID=%s\nDISCORD_CLIENT_SECRET=%s\n' "$CID" "$CSEC" > "$ENV_FILE"
  chmod 600 "$ENV_FILE"
  echo "   Guardadas en $ENV_FILE (solo root puede leerlo)."
else
  echo "==> Ya hay claves de Discord guardadas: las conservo."
fi

echo "==> Servicio (arranca solo al encender el VPS)"
cat > /etc/systemd/system/prinova.service <<UNIT
[Unit]
Description=Prinova Ranked (ladder web)
After=network-online.target
Wants=network-online.target

[Service]
User=prinova
Group=prinova
EnvironmentFile=$ENV_FILE
WorkingDirectory=/var/lib/prinova
ExecStart=/opt/prinova/prinova-ranked -addr :$PORT -data /var/lib/prinova -public-url $URL -admins $ADMINS
Restart=always
RestartSec=3
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/prinova
PrivateTmp=true

[Install]
WantedBy=multi-user.target
UNIT

if command -v ufw >/dev/null && ufw status | grep -q "Status: active"; then
  echo "==> Abriendo el puerto $PORT en el cortafuegos (ufw)"
  ufw allow "$PORT"/tcp
fi

systemctl daemon-reload
systemctl enable prinova >/dev/null 2>&1
systemctl restart prinova
sleep 2
if systemctl is-active --quiet prinova; then
  echo
  echo "✅ Prinova Ranked funcionando en: $URL"
  echo "   En el portal de Discord, la Redirect debe ser exactamente: $URL/auth/callback"
  echo "   Ver registros:  journalctl -u prinova -f"
else
  echo "❌ No arrancó. Mira el motivo con:  journalctl -u prinova -n 30 --no-pager"
  exit 1
fi
