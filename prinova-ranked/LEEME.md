# Prinova Ranked

Ladder 1v1 de la comunidad Prinova (AO: Netplay): cola por Elo, Battle Arenas normales,
reportes de resultado, disputas con pruebas y panel del equipo.

- Un solo programa en Go, sin dependencias externas. Datos en `/var/lib/prinova/prinova.json` + `uploads/`.
- Va aparte de SmashNet (que usa 80/443). Por defecto escucha en el 8080.

## Instalar / actualizar en el VPS (como root)

    curl -fsSL https://raw.githubusercontent.com/lofyisback-web/citron-nextendo-android/prinova/prinova-ranked/vps/instalar.sh -o instalar-prinova.sh
    bash instalar-prinova.sh http://TU_IP:8080 TU_USUARIO_DE_DISCORD

## Compilar

    # la página se arma desde web-src/ (body.html, extra.css, app.js) a web/index.html
    go test ./...
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o vps/prinova-ranked-linux .

Pruebas locales sin Discord: `go run . -dev-login -data /tmp/p` y entra en `http://localhost:8080/auth/dev?name=Ana`.
