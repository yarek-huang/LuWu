package httpapi

import "net/http"

// routes registers every endpoint of the v1 API. All paths live under /api/v1
// and every state changing route authenticates the session, checks Origin and
// CSRF, then runs its idempotent body.
func (s *Server) routes(rt *router) {
	rt.handle("GET /api/v1/health", s.handleHealth)

	// Session lifecycle. These are authentication plumbing, not business
	// actions, so they are exempt from Idempotency-Key.
	rt.handle("POST /api/v1/session/bootstrap", s.handleBootstrap)
	rt.handle("GET /api/v1/session", s.handleSessionInfo)
	rt.handle("POST /api/v1/session/rotate", s.handleSessionRotate)
	rt.handle("DELETE /api/v1/session", s.handleSessionLogout)
	// Login methods and the optional administrator password. GET methods is
	// unauthenticated (the login screen asks before it has a session); the
	// password exchange is throttled; setting or clearing a password needs a
	// logged in session.
	rt.handle("GET /api/v1/session/methods", s.handleSessionMethods)
	rt.handle("POST /api/v1/session/password", s.handlePasswordLogin)
	rt.handle("PUT /api/v1/session/password", s.handlePasswordSet)
	rt.handle("POST /api/v1/session/password/clear", s.handlePasswordClear)

	// Loopback administration channel: only a process that can read the 0600
	// <data dir>/.luwu.admin file can call these (no cookie, no Origin). They
	// exist so an operator never has to restart the service to get a fresh
	// bootstrap credential, to revoke every session, or to reset a forgotten
	// password from the server itself.
	rt.handle("POST /api/v1/local-admin/bootstrap", s.handleLocalAdminBootstrap)
	rt.handle("POST /api/v1/local-admin/sessions/revoke-all", s.handleLocalAdminRevokeAll)
	rt.handle("POST /api/v1/local-admin/password", s.handleLocalAdminPassword)
	// Pairing: an explicitly clicked, authenticated request mints one short
	// lived single use credential for another end. It is plumbing as well, and
	// it is the only place the credential value ever appears.
	rt.handle("POST /api/v1/session/pairing-credentials", s.handleIssuePairingCredential)

	// Business objects.
	rt.handle("GET /api/v1/projects", s.handleListProjects)
	rt.handle("POST /api/v1/projects", s.handleCreateProject)
	rt.handle("GET /api/v1/projects/{id}", s.handleGetProject)
	rt.handle("PATCH /api/v1/projects/{id}", s.handleRenameProject)
	rt.handle("DELETE /api/v1/projects/{id}", s.handleDeleteProject)
	rt.handle("POST /api/v1/projects/{id}/restore", s.handleRestoreProject)
	rt.handle("GET /api/v1/projects/{id}/repositories", s.handleListRepositories)
	rt.handle("POST /api/v1/projects/{id}/repositories", s.handleCreateRepository)
	rt.handle("PATCH /api/v1/projects/{id}/repositories/{repoID}", s.handleUpdateRepository)
	rt.handle("DELETE /api/v1/projects/{id}/repositories/{repoID}", s.handleDeleteRepository)
	rt.handle("POST /api/v1/projects/{id}/repositories/{repoID}/restore", s.handleRestoreRepository)
	rt.handle("POST /api/v1/projects/{id}/repositories/{repoID}/aliases", s.handleCreateRepositoryAlias)
	rt.handle("DELETE /api/v1/projects/{id}/repositories/{repoID}/aliases/{aliasID}", s.handleDeleteRepositoryAlias)

	// Nodes and their entry points. A node check either observes the node
	// (trusted) or records a client self report (never proof).
	rt.handle("GET /api/v1/nodes", s.handleListNode)
	rt.handle("POST /api/v1/nodes", s.handleCreateNode)
	rt.handle("GET /api/v1/nodes/{id}", s.handleGetNode)
	rt.handle("PATCH /api/v1/nodes/{id}", s.handleUpdateNode)
	rt.handle("DELETE /api/v1/nodes/{id}", s.handleDeleteNode)
	rt.handle("POST /api/v1/nodes/{id}/restore", s.handleRestoreNode)
	rt.handle("PATCH /api/v1/nodes/{id}/managed-profile", s.handleUpdateNodeManagedProfile)
	rt.handle("POST /api/v1/nodes/{id}/endpoints", s.handleAddNodeEndpoint)
	rt.handle("DELETE /api/v1/nodes/{id}/endpoints/{endpointID}", s.handleDeleteNodeEndpoint)
	rt.handle("POST /api/v1/nodes/{id}/checks", s.handleNodeCheck)
	rt.handle("GET /api/v1/nodes/{id}/capabilities", s.handleListNodeCapabilities)

	// Manual project configuration: bindings, materials, bots.
	rt.handle("GET /api/v1/projects/{id}/bindings", s.handleListBindings)
	rt.handle("POST /api/v1/projects/{id}/bindings", s.handleCreateBinding)
	rt.handle("PATCH /api/v1/bindings/{id}", s.handleUpdateBindingPath)
	rt.handle("DELETE /api/v1/bindings/{id}", s.handleDeleteBinding)
	rt.handle("POST /api/v1/bindings/{id}/restore", s.handleRestoreBinding)
	rt.handle("POST /api/v1/bindings/{id}/confirmation", s.handleConfirmBinding)
	rt.handle("GET /api/v1/projects/{id}/materials", s.handleListMaterials)
	rt.handle("POST /api/v1/projects/{id}/materials", s.handleCreateMaterial)
	rt.handle("PATCH /api/v1/materials/{id}", s.handleUpdateMaterial)
	rt.handle("DELETE /api/v1/materials/{id}", s.handleArchiveMaterial)
	rt.handle("POST /api/v1/materials/{id}/restore", s.handleRestoreMaterial)
	rt.handle("POST /api/v1/materials/{id}/versions", s.handleCreateMaterialVersion)
	rt.handle("POST /api/v1/materials/{id}/versions/{revision}/authorization", s.handleMaterialAuthorization)
	rt.handle("GET /api/v1/projects/{id}/bots", s.handleListBots)
	rt.handle("POST /api/v1/projects/{id}/bots", s.handleCreateBot)
	rt.handle("GET /api/v1/bots/{id}", s.handleGetBot)
	rt.handle("PATCH /api/v1/bots/{id}", s.handleUpdateBot)
	rt.handle("DELETE /api/v1/bots/{id}", s.handleArchiveBot)
	rt.handle("POST /api/v1/bots/{id}/restore", s.handleRestoreBot)
	rt.handle("POST /api/v1/bots/{id}/versions", s.handleCreateBotVersion)

	// Tasks, assignments and the deliveries a prerequisite depends on.
	rt.handle("GET /api/v1/projects/{id}/tasks", s.handleListTasks)
	rt.handle("POST /api/v1/projects/{id}/tasks", s.handleCreateTask)
	rt.handle("GET /api/v1/tasks/{id}", s.handleGetTask)
	rt.handle("PATCH /api/v1/tasks/{id}", s.handleUpdateTask)
	rt.handle("POST /api/v1/tasks/{id}/archive", s.handleArchiveTask)
	rt.handle("POST /api/v1/tasks/{id}/restore", s.handleRestoreTask)
	// Acceptance routes are registered before the delivery creation route: the
	// candidate list and the evidence a delivery is judged against are part of
	// the same task surface.
	rt.handle("GET /api/v1/tasks/{id}/acceptance-input-suggestions", s.handleAcceptanceInputSuggestions)
	rt.handle("POST /api/v1/tasks/{id}/candidate-sets", s.handleCreateCandidateSet)
	rt.handle("POST /api/v1/tasks/{id}/evidence", s.handleCreateEvidence)
	rt.handle("POST /api/v1/tasks/{id}/evidence-conflicts/{cid}/reviews", s.handleConflictReview)
	rt.handle("GET /api/v1/tasks/{id}/acceptance-review", s.handleAcceptanceReview)
	rt.handle("POST /api/v1/tasks/{id}/acceptance", s.handleAcceptance)
	rt.handle("POST /api/v1/tasks/{id}/reopen", s.handleReopen)
	rt.handle("POST /api/v1/candidates/{id}/availability-checks", s.handleCandidateAvailabilityCheck)
	rt.handle("POST /api/v1/tasks/{id}/assignments", s.handleCreateAssignment)
	rt.handle("GET /api/v1/assignments/{id}", s.handleGetAssignment)
	rt.handle("PATCH /api/v1/assignments/{id}", s.handleUpdateAssignment)
	rt.handle("DELETE /api/v1/assignments/{id}", s.handleRetireAssignment)
	rt.handle("POST /api/v1/assignments/{id}/deliveries", s.handleCreateDelivery)
	rt.handle("POST /api/v1/deliveries/{id}/reviews", s.handleDeliveryReview)
	rt.handle("POST /api/v1/deliveries/{id}/availability-checks", s.handleAvailabilityCheck)

	// Context preflight: a preview and a confirmation credential. This block
	// starts nothing: readiness only reminds the user, and a preflight records a
	// plan without creating a run.
	rt.handle("POST /api/v1/assignments/{id}/preflights", s.handleCreatePreflight)
	rt.handle("GET /api/v1/assignments/{id}/readiness", s.handleAssignmentReadiness)
	rt.handle("GET /api/v1/preflights/{id}", s.handleGetPreflight)

	// Dispatch, reconciliation, cancel, isolation and the separately confirmed
	// bot slot release. They come after the preflight routes because a dispatch
	// only exists downstream of a confirmed preflight credential: nothing here
	// can create a plan, and nothing in the preflight block can start work.
	rt.handle("POST /api/v1/assignments/{id}/dispatches", s.handleDispatch)
	rt.handle("POST /api/v1/assignments/{id}/retries", s.handleRetry)
	rt.handle("GET /api/v1/runs/{id}", s.handleGetRun)
	rt.handle("POST /api/v1/runs/{id}/reconciliations", s.handleReconcile)
	rt.handle("POST /api/v1/runs/{id}/first-instruction-deliveries", s.handleDeliverInstruction)
	rt.handle("POST /api/v1/runs/{id}/isolations", s.handleIsolate)
	rt.handle("POST /api/v1/runs/{id}/bot-slot-releases", s.handleBotSlotRelease)
	// 运行停止与工作树控制（#96）：停止先持久化意图，只有可信结束事实才释放；
	// 工作树检查是只读观测（恢复只读下也允许），清理要求执行已结束、现场干净。
	rt.handle("POST /api/v1/runs/{id}/stop", s.handleStopRun)
	rt.handle("POST /api/v1/runs/{id}/worktree-inspect", s.handleInspectWorktree)
	rt.handle("POST /api/v1/runs/{id}/worktree-cleanup", s.handleCleanupWorktree)
	rt.handle("POST /api/v1/tasks/{id}/cancel", s.handleCancelTask)

	// Event stream and its single use WebSocket ticket.
	rt.handle("GET /api/v1/events", s.handleEvents)
	rt.handle("POST /api/v1/streams/tickets", s.handleIssueTicket)
	rt.handle("GET /api/v1/events/ws", s.handleEventsWS)

	// Terminal stream. Registered after the event stream: the browser
	// attaches over a ticket gated WebSocket, starts read-only, and needs an
	// explicit control grant to write. The inbox reads the pending blockers
	// and the four kinds of fact of the sessions they sit on.
	rt.handle("GET /api/v1/terminals/ws", s.handleTerminalWS)
	rt.handle("GET /api/v1/terminal-sessions", s.handleListTerminalSessions)
	rt.handle("GET /api/v1/terminal-sessions/{id}", s.handleGetTerminalSession)
	rt.handle("GET /api/v1/terminal-sessions/{id}/facts", s.handleTerminalFacts)
	rt.handle("GET /api/v1/terminal-sessions/{id}/blocks", s.handleTerminalBlocks)
	rt.handle("POST /api/v1/terminal-sessions/{id}/blocks/{blockID}/read", s.handleReadBlock)
	rt.handle("POST /api/v1/terminal-sessions/{id}/blocks/{blockID}/resolve", s.handleResolveBlock)
	rt.handle("POST /api/v1/terminal-sessions/{id}/control", s.handleTakeControl)
	rt.handle("DELETE /api/v1/terminal-sessions/{id}/control", s.handleReleaseControl)
	rt.handle("GET /api/v1/inbox", s.handleInbox)
	// Binding a terminal to the execution it shows. The browser names a
	// session at most; the run, its assignment, its task and the node and
	// process identity all come from the acknowledged launch receipt.
	rt.handle("POST /api/v1/runs/{id}/terminal-bindings", s.handleBindTerminal)

	// Recovery mode exit.
	rt.handle("POST /api/v1/control/activation", s.handleActivate)

	// Managed nodes: the connection a person registered, the assembly of a
	// blank node and the distribution of a project repository. They sit after
	// everything they can block: a distribution leaves a pending binding, and a
	// finished job never confirms one.
	rt.handle("GET /api/v1/managed-nodes", s.handleManagedNodes)
	rt.handle("POST /api/v1/managed-nodes/scan", s.handleManagedNodeScan)
	// 受管包的在线拉取（#96）：按 HTTPS 地址下载、核对 SHA-256 后写进受管包目录。
	rt.handle("POST /api/v1/managed-nodes/packages/fetch", s.handleFetchManagedPackage)
	rt.handle("POST /api/v1/nodes/{id}/provision", s.handleNodeProvision)
	rt.handle("POST /api/v1/projects/{id}/distributions", s.handleProjectDistribution)
	rt.handle("GET /api/v1/provision-jobs/{id}", s.handleGetProvisionJob)
	rt.handle("POST /api/v1/provision-jobs/{id}/cancel", s.handleCancelProvisionJob)
	rt.handle("POST /api/v1/provision-jobs/{id}/retry", s.handleRetryProvisionJob)

	// Managed credentials and Git host trust (#75, #77): the keyring a person
	// generates and the tokens they save, the host key record a scan reports
	// and an explicit trust pins, and the ref probe that refuses an SSH host
	// nobody has trusted yet. They sit next to the managed node routes because
	// they read and write the same managed directory.
	rt.handle("GET /api/v1/managed-credentials", s.handleManagedCredentials)
	rt.handle("POST /api/v1/managed-credentials/ssh-keys", s.handleCreateManagedSSHKey)
	rt.handle("DELETE /api/v1/managed-credentials/ssh-keys/{name}", s.handleDeleteManagedSSHKey)
	rt.handle("POST /api/v1/managed-credentials/tokens", s.handleSaveManagedToken)
	rt.handle("DELETE /api/v1/managed-credentials/tokens/{name}", s.handleDeleteManagedToken)
	rt.handle("GET /api/v1/git-known-hosts", s.handleListGitKnownHosts)
	rt.handle("POST /api/v1/git-known-hosts/scan", s.handleScanGitKnownHost)
	rt.handle("POST /api/v1/git-known-hosts", s.handleTrustGitKnownHost)
	rt.handle("POST /api/v1/git-known-hosts/remove", s.handleRemoveGitKnownHost)
	rt.handle("POST /api/v1/projects/{id}/distributions/refs", s.handleListDistributionRefs)

	// Anything else under the API prefix gets the unified error envelope.
	rt.mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, newError(http.StatusNotFound, CodeNotFound, "接口不存在"))
	})
	// The same boundary one level up, so the page handler mounted at "/" can
	// never answer an API shaped path with HTML: a caller that mistypes a
	// version gets the JSON envelope, not the app shell.
	rt.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, newError(http.StatusNotFound, CodeNotFound, "接口不存在"))
	})

	// The page and its static assets live on this very origin, behind the same
	// Host check as the API. It is mounted last and only when a build wired a
	// handler in: with no frontend artifacts the service is API only.
	//
	// It is registered without a method, because the mux refuses a
	// method-specific pattern over a broader path than a method-less one
	// ("GET /" would conflict with "/api/v1/"). The handler answers 405 for
	// anything but GET and HEAD itself, and the API patterns above stay more
	// specific, so an /api path never reaches this.
	if s.deps.Web != nil {
		rt.mux.HandleFunc("/", s.handleWeb)
	}
}
