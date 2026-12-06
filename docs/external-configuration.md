# External configuration

For standard pipeline deployments, Startship reads supported vendor files from
the detected or selected build root, for both Git and ZIP sources. Open the
project's **Source** page and choose **Check source** to preview what a new
production deployment would use. The same preview is available with
`startship projects source external-config PROJECT`.

Settings are resolved field by field: `startship.yaml` first, then saved
dashboard overrides, then the external file, then auto-detection. When multiple
vendor files are found in one build root, only the first applies:
`vercel.json`, `railway.toml`, `railway.json`, `render.yaml`, `fly.toml`.
The preview lists the other files and warns about unsupported fields. Compose
deployments do not use these adapters.

| File | Supported settings |
| --- | --- |
| `vercel.json` | Install and build commands, static output directory, HTTP crons, redirects, local rewrites, and response headers. |
| `railway.toml`, `railway.json` | Dockerfile and Nixpacks builders, build and start commands, watch patterns, HTTP health check path, and restart policy. |
| `render.yaml` | Build and start commands, port (including a literal `PORT` environment variable), health check path, static publish path, and literal environment values. One web or static service is selected; secret references and additional services are not imported. |
| `fly.toml` | Build and start commands when declared, internal port, first applicable HTTP health check path, and literal `[env]` values. |

Routing supports literal paths, named segments such as `/:id`, and named
wildcards such as `/docs/:path*`. External proxy rewrites and conditional
request matching are not supported. HTTP crons run in UTC against an active
local production container, with no external redirects or static-site jobs.
Railway watch patterns filter GitHub pushes after the first successful
deployment and do not affect manually triggered builds. Vendor build hooks
cannot change the instructions inside a repository Dockerfile or Buildpacks
build.

A repository can override individual settings with a top-level `pipeline` in
`startship.yaml`. Use the same stage and field names as the Startship pipeline
API, for example:

```yaml
pipeline:
  build:
    commands:
      - npm ci
      - npm run build
  deploy:
    port: 8080
    health_path: /ready
```

A `StackBlueprint` can also supply these settings from a project matching the
build root. Put credentials in Startship's environment secrets rather than
committing them to the repository.
