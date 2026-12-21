# gantlog-runner

Runner de CI/CD de [Gantlog](https://www.gantlog.com): corre los trabajos de los pipelines (`.gantlog-ci.yml`) de los
repositorios Git de Gantlog **en tus máquinas** (HU-223, ADR-0085). *English below.*

- Solo conexiones HTTPS **de salida**: no abres puertos. El runner pregunta por trabajos (long polling).
- Ejecutor `docker` (cada trabajo en un contenedor de su `image`) o `shell` (en la máquina).
- Cada trabajo clona su commit con un token corto que solo sirve para **leer** ese repo mientras corre; va en una
  cabecera, nunca en la URL.
- Los secretos (variables enmascaradas y el token del trabajo) se tapan con `[MASKED]` en el log **antes** de salir de
  la máquina; Gantlog los vuelve a tapar al guardarlo.
- `config.toml` guarda el token del runner con permisos `0600`.
- Sin dependencias externas: solo la biblioteca estándar de Go.

## Instalar

1. Descarga el binario de tu sistema desde *Releases* (Linux, macOS y Windows; amd64 y arm64) y revisa `SHA256SUMS`.
2. En Gantlog, *Repositorios › Runners* (de la empresa, de un grupo o de un repo), crea un **token de registro**.
3. Registra la máquina:

   ```bash
   gantlog-runner register --url https://app.gantlog.com --tenant <tu-empresa> --name build-01 \
     --executor docker --tags linux,docker
   ```

   Pide el token (`grt_…`) sin mostrarlo en la línea de órdenes (o usa `GANTLOG_REGISTRATION_TOKEN`).
4. Arráncalo con la máquina: `sudo gantlog-runner install` (systemd en Linux, launchd en macOS, tarea programada como
   SYSTEM en Windows desde una consola de administrador). Para probar: `gantlog-runner run`.
5. `gantlog-runner status` muestra si Gantlog acepta el runner y el estado del servicio.

Con Docker:

```bash
docker run -d --name gantlog-runner --restart always \
  -v /var/run/docker.sock:/var/run/docker.sock -v gantlog-runner:/etc/gantlog-runner \
  ghcr.io/e2egantlog/gantlog-runner run
```

(registra antes con `docker run --rm -it -v gantlog-runner:/etc/gantlog-runner … register …`).

## Órdenes

| Orden | Qué hace |
| --- | --- |
| `register` | Da de alta la máquina con un token de registro y guarda `config.toml`. |
| `run` | Pide trabajos y los corre (primer plano; `Ctrl+C` termina los trabajos en curso). |
| `install` / `uninstall` | Instala o quita el servicio. |
| `status` | Configuración, token aceptado y servicio. |
| `unregister` | Borra el runner en Gantlog y su configuración. |
| `version` | Versión. Gantlog avisa en *Runners* si hay una más nueva y rechaza las anteriores a la mínima. |

`config.toml`: `/etc/gantlog-runner/config.toml` (root), `~/.gantlog-runner/config.toml` o
`%ProgramData%\gantlog-runner\config.toml`; `GANTLOG_RUNNER_CONFIG` o `--config` lo cambian. Claves: `url`, `tenant`,
`token`, `name`, `executor`, `tags`, `run_untagged`, `concurrency`, `docker_image`, `work_dir`, `shell`.

## Caché

`cache:` en `.gantlog-ci.yml` (clave, rutas y `policy`: `pull-push`, `pull` o `push`). Gantlog manda la clave ya
expandida y las rutas revisadas (relativas, sin `..`).

- **docker**: cada ruta es un volumen con nombre (`gantlog-cache-<hash del repo, la clave y la ruta>`) montado sobre la
  carpeta del trabajo; persiste entre trabajos del mismo repo y clave en esa máquina. Bórralos con
  `docker volume prune` o `docker volume rm`.
- **shell**: la caché es una carpeta en `<work_dir>/cache/<hash del repo y la clave>`. Con `pull`/`pull-push` se copia
  al clon antes del script; con `push`/`pull-push` se guarda al terminar **bien** el script, en una carpeta nueva que
  reemplaza a la anterior de una vez. Un fallo al guardar solo deja un aviso en el log.
- Los enlaces simbólicos no se copian.

## Artefactos

`artifacts:` (rutas con comodines como `dist/*.jar`, carpetas o archivos, y `when`: `on_success`, `on_failure` o
`always`). Al terminar, el runner junta los archivos (sin enlaces simbólicos ni nada fuera del clon), los comprime en un
zip, lo anuncia a Gantlog con su tamaño y sha256, lo sube a la URL prefirmada que Gantlog le da (sin el token del
runner) y avisa que terminó. Si no hay archivos, no sube nada. Si la subida falla con el script bien, el trabajo falla
como error del runner. Los artefactos cuentan contra el almacenamiento del plan y se guardan 30 días (máximo 90).

## needs / dependencias

Los trabajos con `needs:` (o `dependencies:`) reciben los artefactos de los trabajos anteriores: el runner baja cada zip
de su URL prefirmada, revisa tamaño y sha256 y lo abre en el clon antes del script. Rechaza entradas con rutas absolutas
o que salgan de la carpeta, no crea enlaces simbólicos y limita lo descomprimido (10 veces el zip, mínimo 1 GB, máximo
20 GB). Cualquier fallo es un error del runner.

Requiere el runner **0.2.0** o más nuevo.

## Desarrollo

```bash
go test -race ./...
go build ./cmd/gantlog-runner
```

---

## English

`gantlog-runner` runs the CI/CD jobs of Gantlog Git repositories (`.gantlog-ci.yml`) on your own machines. It only
makes outbound HTTPS calls, runs each job in a Docker container (`docker` executor) or directly on the machine
(`shell`), clones with a short-lived read-only job token sent in a header (never in the URL), masks secrets in the log
before they leave the machine and keeps its own token in a `0600` config file. No third-party dependencies.

Since 0.2.0 it supports `cache:` (named Docker volumes per path with the `docker` executor; a local folder replaced
atomically after a successful script with `shell`), `artifacts:` (zipped, checked with sha256 and uploaded to a
presigned storage URL, never with the runner token) and `needs:`/`dependencies:` (artifacts of earlier jobs are
downloaded, verified and extracted into the build folder, with zip-slip and size guards).

Install: download the binary for your OS from *Releases*, create a registration token in Gantlog › Repositories ›
Runners, then `gantlog-runner register --url https://app.gantlog.com --tenant <company> --name build-01` and
`sudo gantlog-runner install`. See the table above for all commands.

## Licencia / License

[Apache-2.0](LICENSE)
