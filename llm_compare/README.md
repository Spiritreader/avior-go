# Python adapters to `movie_nfo_lib`

The directory name `llm_compare/` is historical: it started with the description
comparison. It is not a pipeline — every adapter for the shared library lives
here, whatever its purpose.

**Rule:** `movie_nfo_lib` is the single source of truth for metadata parsing,
plot extraction, prompts, model mapping and LLM instance selection. Never
reimplement that logic in Go or inside an adapter. If the library lacks a
function, add it upstream and call it through a thin adapter here.

`compare.py` and `extract_log.py` are thin runtime adapters around the shared
`movie_nfo_lib` package. They contain no prompt, model mapping, or log parsing of
their own. The shared library selects model-specific prompts and parses
`.txt`/`.log` metadata.

## compare.py

Input is one JSON object on stdin:

```json
{"left":"description A","right":"description B","threshold":0.79}
```

Output is one JSON object on stdout:

```json
{"score":0.83,"same_content":true,"explanation":"..."}
```

`same_content` is true only when `score > threshold`. The worker supplies the
shared MongoDB threshold. An exact normalized match needs no service request.

Compose joins the external `local` network and defaults `LLM_SERVICE_URL` to
`http://llm-service:8643` (no `/v1` suffix). Configure the `decision` and
`plot_local` routes in the gateway, not with per-instance `OLLAMA_*` settings.
The gateway sets the output budget for each plot chat route. Deploy it before
upgrading the worker. `max_tokens` reports the last requested output budget
(zero for typed Decisions); `tokens_used` includes input tokens.
`used_instance` is the library's logical role for the actual comparison,
`used_model` is the responding model, and `used_url` identifies the gateway,
not the upstream provider.

The worker allows 4 minutes for the complete comparison, because the library
waits up to 2 minutes for an empty Decision quota. An unavailable
service, insufficient text for inference, or invalid result aborts the job
without moving the source or adding a year. A genuine zero score is valid.

## extract_log.py

Input is one JSON object on stdin, `base_path` being the media path without its
extension (the library appends `.txt`, `.log`, …):

```json
{"base_path":"/media/tv/DokHD/Chamaeleon"}
```

Output:

```json
{"title":"Chamäleon","info":"Leben in Farbe","description":"leben in farbe in griechenland ..."}
```

The description comes from `movie_metadata.metadata.extract_txt_metadata`; a
legacy recorder log supplies the plot as plain text between the airtime line and
the first recording timestamp.

The Docker image installs `movie_nfo_lib` in `/opt/avior-venv`. Metadata
extraction does not require the gateway. Adapter errors produce a non-zero
exit status and a diagnostic on stderr.
