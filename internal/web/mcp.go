package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpPath = "/mcp"

type mcpAccountKey struct{}

func (a *App) registerMCP(mux *http.ServeMux) {
	viewer := a.newMCPServer(false)
	operator := a.newMCPServer(true)
	transport := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		if mcpAccount(r.Context()).CanWrite {
			return operator
		}
		return viewer
	}, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 2 << 20,
	})
	authorize := a.bearer(store.TokenMCP, func(w http.ResponseWriter, r *http.Request, account store.AccountAccess) {
		ctx := context.WithValue(r.Context(), mcpAccountKey{}, account)
		transport.ServeHTTP(w, r.WithContext(ctx))
	})
	mux.HandleFunc(mcpPath, func(w http.ResponseWriter, r *http.Request) {
		origins := r.Header.Values("Origin")
		if len(origins) > 0 && (len(origins) != 1 || origins[0] != a.mcpOrigin(r)) {
			http.Error(w, "Недопустимый Origin.", http.StatusForbidden)
			return
		}
		authorize(w, r)
	})
}

func (a *App) mcpOrigin(r *http.Request) string {
	if a.PublicBaseURL != "" {
		return a.PublicBaseURL
	}
	scheme := "http"
	if r.TLS != nil || a.SecureCookie {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func mcpAccount(ctx context.Context) store.AccountAccess {
	account, _ := ctx.Value(mcpAccountKey{}).(store.AccountAccess)
	return account
}

func addMCPTool[In, Out any](server *mcp.Server, name, description string, hints mcp.ToolAnnotations, call func(context.Context, int64, In) (Out, error)) {
	mcp.AddTool(server, &mcp.Tool{Name: name, Description: description, Annotations: &hints},
		func(ctx context.Context, _ *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
			account := mcpAccount(ctx)
			var zero Out
			if account.ID == 0 || (!hints.ReadOnlyHint && !account.CanWrite) {
				return nil, zero, errors.New("Недостаточно прав для этого инструмента.")
			}
			result, err := call(ctx, account.ID, input)
			if err != nil {
				_, message := apiErrorDetails(err)
				return nil, zero, errors.New(message)
			}
			return nil, result, nil
		})
}

func (a *App) newMCPServer(canWrite bool) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "email-multisender", Title: "Email Multisender", Version: "1.0.0"}, nil)
	closed := false
	read := mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &closed}
	addMCPTool(server, "list_campaigns", "Показать рассылки владельца токена с текущими статусами доставки.", read, a.mcpCampaigns)
	addMCPTool(server, "get_campaign", "Показать параметры одной рассылки и её показатели доставки.", read, a.mcpCampaign)
	addMCPTool(server, "get_campaign_statistics", "Показать статистику одной реальной рассылки. Реакции включаются при наличии полученных событий Postbox.", read, a.mcpStatistics)
	addMCPTool(server, "list_groups", "Показать группы владельца токена и число контактов в каждой.", read, a.mcpGroups)
	addMCPTool(server, "list_gateways", "Показать доступные шлюзы, адреса отправителей и режим отправки.", read, a.mcpGateways)
	if canWrite {
		addMCPTool(server, "queue_campaign", "Поставить рассылку в очередь отправки. В боевом режиме письма будут отправлены реальным адресатам. Для повторного запроса используйте тот же request_id.", mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: &closed}, a.mcpEnqueue)
		addMCPTool(server, "set_campaign_queue_state", "Приостановить, возобновить или отменить отправку оставшихся писем рассылки.", mcp.ToolAnnotations{IdempotentHint: true}, a.mcpSetQueueState)
	}
	return server
}

type mcpCursor struct {
	Before int64 `json:"before,omitempty" jsonschema:"Курсор next_before с предыдущей страницы. Ноль означает первую страницу."`
}

type mcpCampaignFilter struct {
	Before   int64 `json:"before,omitempty" jsonschema:"Курсор next_before с предыдущей страницы. Ноль означает первую страницу."`
	Archived bool  `json:"archived,omitempty" jsonschema:"Просматривать архив."`
}

type mcpCampaignID struct {
	ID int64 `json:"id" jsonschema:"Идентификатор рассылки."`
}

func (a *App) mcpCampaigns(ctx context.Context, owner int64, filter mcpCampaignFilter) (apiPage[apiCampaignSummary], error) {
	if filter.Before < 0 {
		return apiPage[apiCampaignSummary]{}, apiInputError("Некорректный курсор.")
	}
	items, err := a.Store.Campaigns(ctx, owner, store.IDPage{Cursor: filter.Before}, filter.Archived)
	return summarizeCampaigns(items), err
}

func (a *App) mcpCampaign(ctx context.Context, owner int64, input mcpCampaignID) (apiCampaignSummary, error) {
	item, err := a.Store.Campaign(ctx, owner, input.ID)
	return summarizeCampaign(item), err
}

func (a *App) mcpGroups(ctx context.Context, owner int64, cursor mcpCursor) (apiPage[apiGroupSummary], error) {
	if cursor.Before < 0 {
		return apiPage[apiGroupSummary]{}, apiInputError("Некорректный курсор.")
	}
	items, err := a.Store.Groups(ctx, owner, store.IDPage{Cursor: cursor.Before})
	return summarizeGroups(items), err
}

type mcpGateway struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Addresses []string `json:"addresses"`
	Default   bool     `json:"default"`
}

type mcpGatewayList struct {
	Mode     string       `json:"mode"`
	Gateways []mcpGateway `json:"gateways"`
}

func (a *App) mcpGateways(ctx context.Context, owner int64, _ struct{}) (mcpGatewayList, error) {
	selected, err := a.defaultGateway(ctx, owner)
	if err != nil {
		return mcpGatewayList{}, err
	}
	result := mcpGatewayList{Mode: a.Mode, Gateways: []mcpGateway{}}
	for _, gateway := range a.gatewayOptions(selected) {
		if addresses := a.gatewayAddresses(gateway.ID); len(addresses) > 0 {
			result.Gateways = append(result.Gateways, mcpGateway{
				ID: gateway.ID, Name: gatewayName(gateway.ID), Addresses: addresses, Default: gateway.ID == selected,
			})
		}
	}
	return result, nil
}

type mcpCampaignStatistics struct {
	Campaign    apiCampaignSummary `json:"campaign"`
	Opened      int                `json:"unique_openers,omitempty"`
	OpenEvents  int                `json:"open_events,omitempty"`
	Clicked     int                `json:"unique_clickers,omitempty"`
	ClickEvents int                `json:"click_events,omitempty"`
	OptOuts     int                `json:"opt_outs,omitempty"`
	Spam        int                `json:"spam_complaints,omitempty"`
}

func (a *App) mcpStatistics(ctx context.Context, owner int64, input mcpCampaignID) (mcpCampaignStatistics, error) {
	campaign, err := a.Store.Campaign(ctx, owner, input.ID)
	if err != nil {
		return mcpCampaignStatistics{}, err
	}
	if campaign.Mode != "postbox" || campaign.TestMessage {
		return mcpCampaignStatistics{}, apiInputError("Статистика доступна для боевых рассылок.")
	}
	result, err := a.Store.StatisticsSummary(ctx, store.StatisticsFilter{Owner: owner, Campaign: campaign.ID})
	if err != nil {
		return mcpCampaignStatistics{}, err
	}
	return mcpCampaignStatistics{
		Campaign: summarizeCampaign(campaign), Opened: result.Opened, OpenEvents: result.OpenEvents,
		Clicked: result.Clicked, ClickEvents: result.ClickEvents, OptOuts: result.OptOuts, Spam: result.Spam,
	}, nil
}

type mcpEnqueueInput struct {
	RequestID string           `json:"request_id" jsonschema:"UUID операции. При повторе запроса используйте то же значение."`
	Campaign  apiCampaignInput `json:"campaign"`
}

func (a *App) mcpEnqueue(ctx context.Context, owner int64, input mcpEnqueueInput) (mcpCampaignID, error) {
	requestID, err := uuid.Parse(strings.TrimSpace(input.RequestID))
	if err != nil || requestID == uuid.Nil {
		return mcpCampaignID{}, apiInputError("Для request_id требуется UUID.")
	}
	id, err := a.enqueueFromAPI(ctx, owner, requestID, input.Campaign)
	return mcpCampaignID{ID: id}, err
}

type mcpQueueStateInput struct {
	ID    int64  `json:"id" jsonschema:"Идентификатор рассылки."`
	State string `json:"state" jsonschema:"Состояние: active, paused или cancelled."`
}

func (a *App) mcpSetQueueState(ctx context.Context, owner int64, input mcpQueueStateInput) (apiCampaignSummary, error) {
	if err := a.changeQueueState(ctx, owner, input.ID, input.State); err != nil {
		return apiCampaignSummary{}, err
	}
	return a.mcpCampaign(ctx, owner, mcpCampaignID{ID: input.ID})
}
