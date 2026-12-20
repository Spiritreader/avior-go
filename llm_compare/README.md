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
their own. The shared library resolves the configured model-specific prompt and
Ollama instance, and parses `.txt`/`.log` metadata.

## compare.py

Input is one JSON object on stdin:

```json
{"left":"description A","right":"description B","threshold":0.7}
```

Output is one JSON object on stdout:

```json
{"score":0.83,"same_content":true,"explanation":"..."}
```

`same_content` is true only when `score > threshold`. The caller supplies and validates the threshold.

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

The runtime sets `PYTHONPATH` to the checked-out `movie_nfo_lib` package and provides its `OLLAMA_*` environment variables. Errors produce a non-zero exit status and a short stderr message.
