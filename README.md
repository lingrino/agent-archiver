# agent archiver

a tool to save web content as markdown. focused on quality over performance or cost. uses an agent provided with archiving and cleanup tools and instructed to produce the highest quality export.

- supports articles, blogs, and other generic web content through scraping tools
- youtube videos are downloaded and transcribed with speaker identification
- x.com links are supported through the api
- pdfs are downloaded and parsed to markdown via reducto
- all content is also summarized with an llm

## running

Install `yt-dlp` and `ffmpeg` and set the [required environment variables](AGENTS.md#environment-variables), including `AA_OPENAI_API_KEY`. Check the configuration before archiving a URL.

```sh
agent-archiver -check-config
agent-archiver -skip-existing -verbose https://example.com/
```

By default, all OpenAI Responses API calls use `gpt-6.3-astra`. Set `AA_MODEL` for extraction, summaries and YouTube speaker identification, and `AA_CLEANUP_MODEL` for web and PDF cleanup. The `-model` and `-cleanup-model` flags override those settings for one run.

The configuration check verifies that credentials are present and local dependencies are installed. It makes no API requests. For a live test, point `-archive-dir` at a scratch directory and inspect the resulting Markdown before starting a batch.

PDF cleanup compares Reducto's output against the original PDF. The [OpenAI file input limit](https://developers.openai.com/api/docs/guides/file-inputs) requires PDFs under 50 MB. Larger documents fail before the Reducto call.

The CLI exits with 0 for success or an existing archive, 1 for retryable errors, 3 for dead links and 4 for incomplete source material. Network failures and interrupted model responses remain retryable.
