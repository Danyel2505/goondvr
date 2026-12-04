# Control desde el teléfono Android

Una app ligera de Android para ver y controlar los programas (uno por PC) desde tu teléfono, de cualquier parte,
con conexión cifrada. No es una página web: es una app nativa pequeña, sin librerías de terceros.

## Qué puedes hacer

- Ver cada PC por separado: canales, quién está en vivo, quién se graba, espacio en disco.
- **Vista previa**: miniatura de cada canal que se renueva cada ~6 segundos mientras miras la pantalla
  (solo se piden las de los canales visibles).
- **Acciones**: pausar, reanudar, añadir y eliminar canales.
- **Ajustes** de cada canal y generales (resolución, grabación automática, límites de disco, detector…).
  La pantalla de ajustes la dibuja la app con lo que le manda el PC, así que un ajuste nuevo del programa aparece
  sin cambiar la app.
- **Avisos**: una notificación cuando un canal que elegiste (o cualquiera del PC) se pone en vivo.

## Qué NO puedes hacer desde el teléfono (a propósito)

Cookies, contraseñas, tokens, webhooks, carpetas, rutas de programas y el codificador de ffmpeg **no** se pueden ver
ni cambiar desde el teléfono. Así, un teléfono perdido no puede filtrar un secreto ni hacer que el PC ejecute o
escriba otra cosa. Eso se sigue haciendo en la página web del PC.

## Cómo se conecta (y por qué es seguro)

```
teléfono ──(Tailscale: túnel cifrado)──▶ PC:8443 (HTTPS con certificado propio)
```

1. **Tailscale** (gratis para uso personal) crea una red privada cifrada entre tus PCs y tu teléfono. No abres
   ningún puerto en el router.
2. El programa abre un puerto propio (8443 por defecto) con **HTTPS**. Su certificado es autofirmado y la app lo
   **fija por su huella (SHA-256)**: solo habla con el PC con el que se emparejó, aunque alguien se haga pasar por él.
3. El PC solo acepta conexiones de Tailscale (100.64.0.0/10) y de sí mismo. Las demás se cierran antes de leer nada.
   (Ajustes → Mobile → «Quién puede conectarse» permite también tu red local, o cualquier dirección.)
4. **Emparejar** = un enlace de un solo uso que caduca a los 10 minutos. El PC guarda solo el *hash* del token
   de cada teléfono, nunca el token.
5. Intentos fallidos desde una misma dirección (8 en 1 minuto) bloquean esa dirección 5 minutos.

Límites que debes conocer:

- La página web normal del PC (puerto 8080) **no tiene contraseña por defecto**. Quien llegue a ella podría crear un
  enlace de emparejamiento. Arranca el programa con `--admin-username` y `--admin-password`, o no la expongas fuera
  de tu PC. El panel Mobile te avisa mientras no haya contraseña.
- El token del teléfono se guarda en el almacenamiento privado de la app (sin copias de seguridad), **sin cifrado
  adicional del Keystore**. Pon bloqueo de pantalla al teléfono. Si lo pierdes, revócalo (más abajo).
- Si cambias el certificado del PC (borras la carpeta `conf`), hay que volver a emparejar: es lo esperado.

## Paso 1 — Tailscale

1. Crea la cuenta en tailscale.com e instala Tailscale **en cada PC y en el teléfono** con la misma cuenta.
2. Activa en el teléfono «VPN siempre activa» (Ajustes de Android → Red → VPN → Tailscale) para que los avisos
   funcionen con la pantalla apagada.
3. Anota el nombre o la IP Tailscale de cada PC (empieza por 100.). El panel Mobile las sugiere.
4. Windows pedirá permiso de firewall la primera vez que se active el acceso móvil: permite **redes privadas**.

## Paso 2 — Obtener el APK (GitHub Actions en tu fork)

El APK se compila en los servidores de GitHub, no en tu PC:

1. En tu fork `Danyel2505/goondvr`: pestaña **Actions** → si pide permiso, «I understand my workflows, go ahead and
   enable them».
2. Elige el flujo **android-apk** → **Run workflow** (rama `community-modifications`).
   (También se ejecuta solo cuando cambia algo dentro de `android/`.)
3. Espera unos minutos. Al terminar, entra en la ejecución y descarga **goondvr-remote-apk** (sección *Artifacts*;
   es un zip con `goondvr-remote.apk`). El resumen de la ejecución muestra el SHA-256 del APK.
4. Pasa el APK al teléfono (cable, nube, lo que prefieras) y ábrelo. Android te pedirá permitir instalar apps de
   esa fuente: es lo normal para un APK que no viene de Play Store.
5. **Si la ejecución falla**, copia el error (pestaña de la ejecución → paso «Build») y envíamelo para corregirlo.

### Actualizar sin perder los PCs emparejados (recomendado)

Si no configuras clave, cada compilación usa una **clave temporal**: para instalar una versión nueva hay que
desinstalar la anterior y volver a emparejar. Para evitarlo, crea tu clave una sola vez (en cualquier PC con Java):

```
keytool -genkeypair -keystore goondvr.jks -alias goondvr -keyalg RSA -keysize 2048 -validity 10000 -storepass TU_CONTRASEÑA -keypass TU_CONTRASEÑA -dname "CN=GoondVR Remote"
```

Convierte el archivo a texto (PowerShell: `[Convert]::ToBase64String([IO.File]::ReadAllBytes("goondvr.jks"))`) y guárdalo
en tu fork: Settings → Secrets and variables → Actions → New repository secret:

- `ANDROID_KEYSTORE_BASE64` = el texto largo.
- `ANDROID_KEYSTORE_PASSWORD` = TU_CONTRASEÑA (la misma para el almacén y la clave).

**Guarda `goondvr.jks` y la contraseña en un lugar seguro y no los subas al repositorio**: quien los tenga puede
firmar actualizaciones falsas de la app. Si los pierdes, solo tendrás que volver a emparejar.

## Paso 3 — Emparejar un PC

1. En el PC abre la página web del programa → Ajustes → pestaña **Mobile**.
2. Activa «Allow the Android app to connect to this PC», elige el puerto y pulsa «Apply».
3. En «Host» pon la IP o el nombre Tailscale del PC y pulsa «Create pairing link». Verás el enlace y el código (caduca a los
   10 minutos). El panel muestra también el comienzo de la huella del certificado.
4. Envía el enlace al teléfono (un chat contigo mismo sirve) y tócalo, o abre la app → **Añadir PC** → **Pegar**.
5. La app muestra a qué PC se va a emparejar y la huella: comprueba que empieza igual que la del panel y pulsa
   **Emparejar**.

Repite para cada PC: cada uno aparece como un PC independiente en la lista.

### Si no empareja: mira la consola del PC

Desde la versión nolag10 el programa escribe en su consola qué pasa con el teléfono:

- `INFO  mobile: listening on port 8443 (who can connect: tailscale)` → el acceso móvil está activo. Si no aparece, no se activó (Ajustes → Mobile → Apply).
- `WARN  mobile: connection from 192.168.… refused` → el teléfono llega, pero desde una dirección no permitida (ver tabla de abajo).
- `WARN  mobile: pairing from … refused: the pairing code is wrong or has expired` → enlace caducado o ya usado.
- `INFO  mobile: phone "…" paired from 100.…` → emparejado.
- Si no aparece **ninguna** línea al intentarlo, la conexión ni llega al PC: Tailscale apagado, IP equivocada o firewall de Windows.

## Uso

- **Lista de PCs**: cada uno muestra «Grabando · En vivo · canales · Disco». Mantén pulsado un PC para olvidarlo.
- **Pantalla de un PC**: barra de disco, y los canales ordenados (grabando, en vivo sin grabar, fuera de línea, pausados).
  Botones: **Añadir canal**, **Ajustes** (generales del PC) y **Avisos**. Toca un canal para: ajustes del canal,
  «Avisarme cuando esté en vivo» o eliminarlo (sus grabaciones no se borran). El botón de cada fila pausa o reanuda.
- Si el PC no responde, verás el motivo arriba (¿Tailscale activo? ¿PC encendido?) y se conservan los últimos datos.
- La app solo consulta mientras está abierta en pantalla (cada 5 s en un PC, cada 10 s en la lista).

### Avisos

- Elige por PC: **No avisar**, **Solo canales elegidos** o **Todos**.
- La app mira cada ~15 minutos (el mínimo que Android permite) y avisa de los canales que se pusieron en vivo
  desde la vez anterior; si estuvo en vivo y terminó entre dos revisiones, avisa igualmente («estuvo en vivo hace un
  momento»). El ahorro de batería de Android puede retrasar las revisiones. No hay servidor intermedio ni servicio
  encendido todo el día.
- Android 13 o superior pedirá permiso para mostrar notificaciones.
- Necesita que Tailscale esté activo en el teléfono; si el PC no responde, esa revisión se salta sin avisos de error.

## Revocar un teléfono / teléfono perdido

En el PC: Ajustes → Mobile → «Paired phones» → **Revoke**. Desde ese momento su token deja de funcionar. En el
propio teléfono, «Olvidar» solo borra el PC de la app.
Ante una pérdida: revoca el teléfono en cada PC y, si quieres, quítalo de tu cuenta Tailscale.

## Problemas frecuentes

| Síntoma | Causa probable |
|---|---|
| «No se pudo abrir la conexión segura» | El PC cerró la conexión porque la dirección del enlace no es de Tailscale (por ejemplo, pusiste la IP de tu red local). Usa la IP/nombre Tailscale (100.…) del PC, o elige «Also my local network» en Ajustes → Mobile solo para probar en la misma Wi-Fi. La consola del PC lo dice: `WARN  mobile: connection from … refused`. |
| «El código es incorrecto o caducó» | El enlace dura 10 minutos y sirve una vez. Crea otro en el PC. |
| «Sin conexión con el PC» | Tailscale apagado en el teléfono o el PC, el programa no está en marcha, o el acceso móvil está desactivado en el panel. |
| «El certificado no coincide» | El PC regeneró su certificado (se borró `conf`) o es otro equipo en esa IP. Olvida el PC y vuelve a emparejar con un enlace nuevo. |
| «Este teléfono ya no está emparejado» | Se revocó el teléfono en el PC. Olvídalo y empareja de nuevo. |
| «Demasiados intentos fallidos» | Espera 5 minutos. |
| Enlace inválido o caducado | Los enlaces duran 10 minutos y se usan una vez: crea otro. |
| Las miniaturas no aparecen | El PC no puede descargarlas (sin internet o el sitio no ofrece vista previa para ese canal). |
| Windows bloquea la conexión | Permite el programa en el firewall para redes privadas (Tailscale cuenta como red privada). |

## Lo que no está (todavía)

Código QR de emparejamiento, notificaciones push instantáneas (hoy se revisa cada ~15 min), traducción al español de
los nombres de los ajustes (vienen del PC, en inglés), modo claro, y cifrado adicional del token con el Keystore de
Android.
