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

Install: download the binary for your OS from *Releases*, create a registration token in Gantlog › Repositories ›
Runners, then `gantlog-runner register --url https://app.gantlog.com --tenant <company> --name build-01` and
`sudo gantlog-runner install`. See the table above for all commands.

## Licencia / License

[Apache-2.0](LICENSE)
