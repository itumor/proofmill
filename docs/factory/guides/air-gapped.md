# Without internet

The factory calls only what is in `factory.yaml`. It has no telemetry, no update check and no price list from outside. So a closed network needs three things inside: the images, a model server, and your tracker and forge.

## 1. Bring the images in

On a machine with internet, build and collect them:

```bash
make -C deploy image harness
```

Get the images of the checks, in the folder of your `factory.yaml`. Each is pulled by its digest, so you get exactly the tested one, and then gets a plain name, because a saved image loses its digest:

```bash
proofmill packs images | grep -v ^proofmill/ | while read -r i; do docker pull "$i" && docker tag "$i" "${i%@*}"; done
```

```bash
docker save proofmill:latest proofmill-opencode:1.19.6 $(proofmill packs images | sed 's/@.*//') | gzip > proofmill-images.tar.gz
```

Images whose name starts with `proofmill/` are [built on your machine](../judge/README.md#settings); do that before you save. `packs images` lists only what the packs of your routes need.

Print the settings with the plain names, and put them into `factory.yaml`. If it has a `features:` block, add the lines to that one, because a second block with the same name is an error:

```bash
proofmill packs settings
```

Carry the file over and load it on the machine of the factory:

```bash
docker load < proofmill-images.tar.gz
```

If you push the images to a registry of your own instead, write its names there. The images of the harnesses are in `features.model_choice.images`, and that of the proxy is `features.sandbox.proxy_image`.

## 2. Point it at your servers

```yaml
version: 1
connections:
  gl: { type: gitlab, url: "https://gitlab.corp.example", ca_file: company.pem, token: "file:/run/secrets/gitlab" }
routes:
  - from: { connection: gl, labels: [factory] }
    to: { connection: gl, repos: [platform/api] }
models:
  planner:  { harness: opencode, provider: openai-compatible, url: "http://models.corp.example:8000/v1", model: MODEL-A }
  writer:   { harness: opencode, provider: openai-compatible, url: "http://models.corp.example:8000/v1", model: MODEL-A }
  reviewer: { harness: opencode, provider: openai-compatible, url: "http://models.corp.example:8000/v1", model: MODEL-B }
features:
  sandbox: { on: true, private_ranges: ["10.0.0.0/8"] }
  model_choice:
    on: true
    prices:
      MODEL-A: { input: 0, output: 0 }
      MODEL-B: { input: 0, output: 0 }
```

- The model server has to speak the OpenAI API, as vLLM, llama.cpp and Ollama do. `doctor` says so when harness and server do not fit.
- `private_ranges` opens the networks in which the model server lies. Everything else in them stays closed, because a worker reaches only its model and the names in `allow_hosts`.
- A price of 0 is fine for a model of your own. `limits.usd_per_run` then stops nothing, so watch the ten minutes that each round may take.

## 3. Check it

```bash
proofmill doctor
```

The proof in the repo is `TestComposeWithoutInternet`: a job starts and finishes on a machine whose way out is blocked, and a call to any other host is seen and fails.
