package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/lingrino/agent-archiver/internal/archive"
	"github.com/lingrino/agent-archiver/internal/config"
	"github.com/lingrino/agent-archiver/internal/llm"
	"github.com/lingrino/agent-archiver/internal/tool"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"
	"github.com/openai/openai-go/v4/shared"
)

const maxIterations = 20

// Both passes emit entire documents. This budget includes reasoning tokens.
const documentMaxTokens = 128000

const submitToolName = "submit_extraction"

// ErrIncomplete signals that the full content could not be captured — the page
// is paywalled, login-gated, truncated, or the agent had low confidence in the
// extraction. Callers should treat this as a permanent skip (log it) rather
// than archiving a partial/teaser copy or retrying.
var ErrIncomplete = errors.New("content incomplete or paywalled")

// ErrRefused indicates that no part of the model output may be used.
var ErrRefused = llm.ErrRefused

type Agent struct {
	client       *openai.Client
	registry     *tool.Registry
	model        string
	cleanupModel string
	verbose      bool
}

func New(cfg *config.Config, registry *tool.Registry) *Agent {
	cleanupModel := cfg.CleanupModel
	if cleanupModel == "" {
		cleanupModel = cfg.Model
	}
	return &Agent{
		client:       llm.NewClient(cfg.OpenAIAPIKey),
		registry:     registry,
		model:        cfg.Model,
		cleanupModel: cleanupModel,
		verbose:      cfg.Verbose,
	}
}

// Archive runs the two-phase pipeline: extraction then cleanup.
// It returns the archive and cumulative token usage across all API calls.
func (a *Agent) Archive(ctx context.Context, targetURL string) (*archive.Archive, *Usage, error) {
	var usage Usage

	// Phase 1: Extraction
	if a.verbose {
		log.Printf("phase 1: extracting content from %s", targetURL)
	}

	extractionResult, err := a.extract(ctx, targetURL, &usage)
	if err != nil {
		return nil, &usage, fmt.Errorf("extraction: %w", err)
	}

	if extractionResult.Confidence == "low" {
		return nil, &usage, fmt.Errorf("extraction confidence too low — the agent could not reliably extract content from this URL: %w", ErrIncomplete)
	}

	if !extractionResult.ContentComplete {
		return nil, &usage, fmt.Errorf("extracted content is incomplete (paywall, login wall, or truncated body): %w", ErrIncomplete)
	}

	// Phase 2: Cleanup
	if a.verbose {
		log.Printf("phase 2: cleaning up extracted markdown")
	}

	cleanedMarkdown, err := a.cleanup(ctx, extractionResult.Markdown, &usage)
	if err != nil {
		return nil, &usage, fmt.Errorf("cleanup: %w", err)
	}

	return &archive.Archive{
		Metadata: archive.Metadata{
			Title:        extractionResult.Title,
			Author:       extractionResult.Author,
			Date:         extractionResult.Date,
			Type:         archive.ContentType(extractionResult.Type),
			Summary:      extractionResult.Summary,
			URL:          targetURL,
			DownloadedAt: time.Now().UTC(),
		},
		Content: cleanedMarkdown,
		Domain:  archive.DomainFromURL(targetURL),
		Slug:    archive.SlugFromURL(targetURL),
	}, &usage, nil
}

type extractionResponse struct {
	Title      string `json:"title" jsonschema_description:"The article title"`
	Author     string `json:"author" jsonschema_description:"Author name if found, or empty string"`
	Date       string `json:"date" jsonschema_description:"Publication date in YYYY-MM-DD format if found, or empty string"`
	Type       string `json:"type" jsonschema:"enum=article,enum=video,enum=tweet,enum=documentation,enum=discussion,enum=paper,enum=page" jsonschema_description:"The type of content: article (blog posts, news, essays, newsletters), video (YouTube, Vimeo, etc.), tweet (X/Twitter posts), documentation (docs, API references), discussion (forum posts, HN threads), paper (academic papers, whitepapers, RFCs), page (generic web page, landing page)"`
	Markdown   string `json:"markdown" jsonschema_description:"The full article content as clean markdown"`
	Summary    string `json:"summary" jsonschema_description:"A concise summary paragraph of 3-8 sentences capturing the key ideas of the content"`
	Confidence string `json:"confidence" jsonschema:"enum=high,enum=medium,enum=low" jsonschema_description:"Your confidence that the full article was extracted correctly"`
	// ContentComplete must be false whenever the full body could not be
	// captured — paywalls, login/subscriber walls, metered previews, truncated
	// teasers, or "continue reading" gates. When false the archive is rejected
	// rather than storing a partial copy.
	ContentComplete bool `json:"content_complete" jsonschema_description:"true ONLY if the COMPLETE article body was captured. false if the content is paywalled, login-gated, a subscriber-only preview, truncated, or otherwise partial — even if some text was extracted."`
}

func submitExtractionTool() responses.ToolUnionParam {
	return responses.ToolUnionParam{OfFunction: &responses.FunctionToolParam{
		Name:        submitToolName,
		Description: openai.String("Submit the complete extracted markdown and metadata, or report incomplete content when the full text is unavailable."),
		Parameters:  tool.GenerateJSONSchema[extractionResponse](),
		Strict:      openai.Bool(true),
	}}
}

func (a *Agent) extract(ctx context.Context, targetURL string, usage *Usage) (*extractionResponse, error) {
	prompt := fmt.Sprintf("Extract the full article content from this URL: %s", targetURL)
	input := responses.ResponseInputParam{responses.ResponseInputItemParamOfMessage(prompt, "user")}
	params := responses.ResponseNewParams{
		Model:           a.model,
		Instructions:    openai.String(extractionSystemPrompt),
		MaxOutputTokens: openai.Int(documentMaxTokens),
		Reasoning:       shared.ReasoningParam{Effort: shared.ReasoningEffortMedium},
		Tools:           append(a.registry.OpenAITools(), submitExtractionTool()),
		ToolChoice: responses.ResponseNewParamsToolChoiceUnion{
			OfToolChoiceMode: param.NewOpt(responses.ToolChoiceOptionsRequired),
		},
		ParallelToolCalls: openai.Bool(false),
	}
	fetched := false
	for i := range maxIterations {
		if a.verbose {
			log.Printf("  extraction loop iteration %d", i+1)
		}
		params.Input.OfInputItemList = input
		resp, err := llm.Stream(ctx, a.client, params)
		if err != nil {
			return nil, err
		}
		usage.add(a.model, resp.Usage)

		// Store is disabled. Replay every item, including encrypted reasoning,
		// before appending the corresponding function output.
		var calls []responses.ResponseFunctionToolCall
		for _, item := range resp.Output {
			input = append(input, param.Override[responses.ResponseInputItemUnionParam](json.RawMessage(item.RawJSON())))
			if item.Type == "function_call" {
				calls = append(calls, item.AsFunctionCall())
			}
		}
		if len(calls) == 0 {
			return nil, fmt.Errorf("agent ended without calling %s", submitToolName)
		}
		for _, call := range calls {
			if call.Name == submitToolName {
				if len(calls) != 1 || !fetched {
					return nil, errors.New("extraction submitted before successful retrieval")
				}
				var result extractionResponse
				if err := json.Unmarshal([]byte(call.Arguments), &result); err != nil {
					return nil, fmt.Errorf("parsing extraction: %w", err)
				}
				// With parallel calls disabled, a submission on the second turn
				// has seen only one fetch. A partial render of a public article
				// shouldn't by itself put the URL on the permanent skip list.
				if i == 1 && (result.Confidence == "low" || !result.ContentComplete) {
					check := responses.ResponseInputItemParamOfFunctionCallOutput(
						"Please verify the same public URL with another fetch before marking it incomplete. If the full body is still unavailable, report it as incomplete.")
					check.OfFunctionCallOutput.CallID = openai.String(call.CallID)
					input = append(input, check)
					continue
				}
				if strings.TrimSpace(result.Markdown) == "" {
					return nil, errors.New("agent returned empty markdown content")
				}
				return &result, nil
			}
			if call.CallID == "" {
				return nil, fmt.Errorf("missing call ID for %s", call.Name)
			}
			if a.verbose {
				log.Printf("  calling tool: %s", call.Name)
			}
			result, err := a.registry.Execute(ctx, call.Name, json.RawMessage(call.Arguments))
			if err != nil {
				if a.verbose {
					log.Printf("  tool %s error: %v", call.Name, err)
				}
				result = "Tool error: " + err.Error()
			} else {
				// Search snippets may inform a summary but cannot establish
				// whether the source article itself is available.
				if call.Name != "web_search" && strings.TrimSpace(result) != "" {
					fetched = true
				}
				if len(result) > 200000 {
					result = result[:200000] + "\n\n[content truncated due to size]"
				}
			}
			output := responses.ResponseInputItemParamOfFunctionCallOutput(result)
			output.OfFunctionCallOutput.CallID = openai.String(call.CallID)
			input = append(input, output)
		}
	}
	return nil, fmt.Errorf("extraction loop exceeded %d iterations", maxIterations)
}

// PDFCleanup is the result of cleaning up a PDF's parsed markdown against the
// original PDF document.
type PDFCleanup struct {
	Markdown string `json:"markdown" jsonschema_description:"The final cleaned-up markdown of the entire document, with figure images embedded at their correct positions"`
	Title    string `json:"title" jsonschema_description:"The document title"`
	Author   string `json:"author" jsonschema_description:"Author name(s) if found, comma-separated, or empty string"`
	Date     string `json:"date" jsonschema_description:"Publication date in YYYY-MM-DD format (or YYYY-MM, YYYY) if found, or empty string"`
	Summary  string `json:"summary" jsonschema_description:"A concise summary of 3-8 sentences capturing the key ideas of the document"`
}

// CleanupPDF runs a final review pass over the parser's markdown using the
// original PDF as ground truth. The LLM fixes extraction errors, places figure
// images at their correct positions, and returns finalized markdown + metadata
// along with the API token usage for cost reporting.
func (a *Agent) CleanupPDF(ctx context.Context, markdown string, figures []tool.PDFFigure, pdfPath string) (*PDFCleanup, *Usage, error) {
	var usage Usage
	pdfBytes, err := os.ReadFile(pdfPath)
	if err != nil {
		return nil, &usage, fmt.Errorf("reading PDF: %w", err)
	}
	pdfData := base64.StdEncoding.EncodeToString(pdfBytes)

	var userText strings.Builder
	userText.WriteString("Below is the parser's markdown output for the attached PDF. ")
	userText.WriteString("Clean it up against the PDF, applying the formatting rules in the system prompt.\n\n")
	userText.WriteString("Parser markdown:\n\n```\n")
	userText.WriteString(markdown)
	userText.WriteString("\n```\n")
	if len(figures) > 0 {
		userText.WriteString("\nFigure images extracted by the parser. Insert each one as ![caption](url) at the position in the document where it appears in the PDF:\n\n")
		for i, f := range figures {
			fmt.Fprintf(&userText, "%d. ", i+1)
			if f.Page > 0 {
				fmt.Fprintf(&userText, "(page %d) ", f.Page)
			}
			if f.Caption != "" {
				fmt.Fprintf(&userText, "%q\n   ", f.Caption)
			}
			fmt.Fprintf(&userText, "URL: %s\n", f.URL)
		}
	}

	content := responses.ResponseInputMessageContentListParam{
		{OfInputFile: &responses.ResponseInputFileParam{
			Filename: openai.String("document.pdf"),
			FileData: openai.String("data:application/pdf;base64," + pdfData),
		}},
		responses.ResponseInputContentParamOfInputText(userText.String()),
	}
	resp, err := llm.Stream(ctx, a.client, responses.ResponseNewParams{
		Model:           a.cleanupModel,
		MaxOutputTokens: openai.Int(documentMaxTokens),
		Reasoning:       shared.ReasoningParam{Effort: shared.ReasoningEffortXhigh},
		Instructions:    openai.String(pdfCleanupSystemPrompt),
		Input: responses.ResponseNewParamsInputUnion{OfInputItemList: responses.ResponseInputParam{
			responses.ResponseInputItemParamOfMessage(content, "user"),
		}},
		Text: llm.JSONFormat("pdf_cleanup", tool.GenerateJSONSchema[PDFCleanup]()),
	})
	if err != nil {
		return nil, &usage, fmt.Errorf("PDF cleanup: %w", err)
	}
	usage.add(a.cleanupModel, resp.Usage)
	var result PDFCleanup
	if err := resp.DecodeStructuredOutput(&result); err != nil {
		return nil, &usage, fmt.Errorf("parsing PDF cleanup: %w", err)
	}
	if strings.TrimSpace(result.Markdown) == "" {
		return nil, &usage, errors.New("model returned empty PDF markdown")
	}
	return &result, &usage, nil
}

// Summarize generates a concise summary of a thread or transcript.
func (a *Agent) Summarize(ctx context.Context, content string) (string, error) {
	resp, err := llm.Stream(ctx, a.client, responses.ResponseNewParams{
		Model:           a.model,
		MaxOutputTokens: openai.Int(8192),
		Reasoning:       shared.ReasoningParam{Effort: shared.ReasoningEffortMedium},
		Instructions:    openai.String(summarizeSystemPrompt),
		Input:           responses.ResponseNewParamsInputUnion{OfString: openai.String(content)},
	})
	if err != nil {
		return "", fmt.Errorf("summarize: %w", err)
	}
	return llm.FinalText(resp)
}

func (a *Agent) cleanup(ctx context.Context, markdown string, usage *Usage) (string, error) {
	resp, err := llm.Stream(ctx, a.client, responses.ResponseNewParams{
		Model:           a.cleanupModel,
		MaxOutputTokens: openai.Int(documentMaxTokens),
		Reasoning:       shared.ReasoningParam{Effort: shared.ReasoningEffortXhigh},
		Instructions:    openai.String(cleanupSystemPrompt),
		Input:           responses.ResponseNewParamsInputUnion{OfString: openai.String(markdown)},
	})
	if err != nil {
		return "", err
	}
	usage.add(a.cleanupModel, resp.Usage)
	return llm.FinalText(resp)
}
