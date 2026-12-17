# Rule Hub 介面重構與驗收

### 2026-12-16 追加修正 · 資料源詳情刷新

- 先前的「刷新列表」在等待時卸載搜尋與表格。實測 1366 × 768 捲動從 124px 回到 0，390 × 844 從 540px 回到 211px。
- `Sources.tsx` 對同一來源的目錄啟用 `useLoad` 局部更新。刷新按鈕顯示進度，保留焦點、篩選與已展開的欄位。暫時斷網會提示正在顯示上次結果，重試成功後替換。其他讀取預設行為不變。
- 部署後以 Chrome 實際滑鼠操作檢查 MySQL、Oracle 與 StarRocks 在 1920 × 1080、1366 × 768、390 × 844 的 9 組畫面。逐幀確認表格持續掛載，捲動位置保持不變。另跑 11 項 Playwright 測試均通過，含新增的兩項刷新與斷網回歸。自動定位按鈕可能在滑鼠按下前捲動頁面，因此另以畫面座標執行滑鼠按下與放開檢查。
- `/healthz` 回傳 ready，實際提供的 `index-QL_c3c-U.js` 與本機建置逐位元組一致。下方整體驗收統計及截圖保留為首次重構的紀錄。

以 frontend/src/main.tsx 的分派、Centers.tsx 的權限表與各頁的查詢參數為準。以下共 21 個一般選單入口。動態值、Tab 和別名分開列示，不按資料筆數重複計數。作用域前綴可省略或使用 /records/:scope、/workspaces/:scope。首次盤點已擷取本機 1920 × 1080 畫面。各路由與狀態的最終量測另附於驗收紀錄。

|入口|頁面與源檔（frontend/src，省略 .tsx）|子頁面、區域與操作|局部狀態及動效檢查|
|---|---|---|---|
|/sources|資料源管理 Sources|概況、搜尋、資料源表、編輯／測試／停用／刪除|指標、測試結果、無匹配、權限|
|/datasets|資料集目錄 DatasetCatalog|歷史、分類、欄位、血緣、修訂、預覽|條件組、保留欄、空目錄|
|/scenes|分析單元 Resources、SceneFields、SceneLocalParameters、SceneParameters|狀態、標籤、overview、scope、parameters、批量綁定|值映射、草稿、配置／預覽|
|/rule-configurations|規則配置 Resources、RuleConfigurationFlow、RuleEditor、RuleScopeReview、OperatorReview|workflow、邏輯與樣式、重用、排序、潤色、核對、試算|衝突、依賴、進度、發布檢查|
|/topics|分析主題 Resources、TopicFields、TopicOutputs、EffectResult、TopicConclusion|overview、sections、outputs、api-document、主題及單元結論|選擇器、預覽、證據、報告|
|/versions|版本記錄 main、VersionSwitch|物件、版本狀態、歷史、比較與切換|目前／歷史／下線、備份|
|/operators|內建算子 Studio|清單、階段、搜尋、範例|卡片、無匹配|
|/custom-operators|自訂算子 Studio|草稿、單步設計、版本|選取、試算、停用確認|
|/compositions|組合算子 Studio|組合步驟、設計、比較|同列對齊、折疊|
|/operator-tests|算子測試 Studio、ChainParameters|參數、選集、插入、試算|無來源、使用明細|
|/operator-versions|算子版本 Studio|版本列表、步驟及比較|選取上限、停用狀態|
|/flows|加工流程 Studio|流程表、草稿操作、設計連結|空清單、刪除確認|
|/designer|視覺化編排 Studio|節點、算子庫、試算結果、發布|拖曳、鍵盤替代、等待|
|/debug|執行調試 Studio|輸入樣本、重播、執行路徑|無資料、背景試算|
|/runs|執行記錄 Studio|最近執行、狀態與關鍵字、展開、再次執行|執行統計、長表格|
|/service-catalog|資料目錄 Centers、TopicAPIDocument|主題搜尋、契約展開、預覽及授權|版本、呼叫量、授權方|
|/parameter-assets|參數與輸出契約 ParameterAssets、Centers|參數類型、日期、範圍、編輯、移交、刪除、tab=output|必填、無值、選中、日期面板|
|/service-versions|版本與發布 main|主題發版人、變更說明與狀態|篩選、比較入口|
|/api-keys|服務授權 APIKeys|憑據、簽發、編輯、重置／撤銷、呼叫日誌及詳情|權限、單次顯示、複製|
|/members|成員 WorkspaceAdmin|搜尋、角色、資產、切換角色及狀態|本人限制、確認框|
|/logs|操作日誌 WorkspaceAdmin、APIKeys|呼叫／審計、篩選、刷新、載入更多、詳情|Tab、統計、空結果、錯誤|

### 其他分支

- / 與未登入狀態、登入錯誤、帳號、登出、未儲存攔截、未知路徑與無權限。main、Brand、Centers，桌面導覽與行動抽屜。
- /sources/new、/sources/:id。Sources、PagingFields、FixedQueryInputs。資料庫與 HTTP、授權、分頁、連線測試、資料集與欄位。
- /datasets 的 new=base 或 filtered、id、source、relation、parent、edit、saved。Studio 的 new、code、use、run。
- /scenes、/rule-configurations、/topics、/services/conclusion-services 各有 /new 與 /:code。規則新建可帶 scene，舊單元 logic、style 轉到規則。versions 深連結開啟切換或版本歷史。結論服務另含 overview、bindings。
- /services、/services/data-services、/services/rule-services、/platform、/callers、/result-tables 為相容、停用或轉址。ResultTables 的舊登記表單無現行路由，保留實作。
- /topic-api-docs/:id#token 由 SharedTopicAPIDocument 獨立掛載。報告在預覽內，沒有獨立 Dashboard、報告路由、原有繪圖套件或虛擬捲動路由。

### 盤點與基線

1. 導覽與管理列表。原本有可聚焦的表格區域，資料源的頁名與 Tab 重複，主動作與一般操作區別弱。
2. 資料源表單與彈窗。已有欄位校驗和固定頁尾，灰紫色輸入框、背景及卡片邊界接近。
3. 分析單元與規則。既有雙欄預覽能保留編輯現場，長卡片與密集操作缺少層級。
4. 算子與管理。算子清單重複使用同色標記，成員與版本頁搜尋框和有標籤的選單未對齊。呼叫統計僅有表格。

### JSX 靜態覆蓋清冊

使用 TypeScript AST 掃描 src 下的 TSX 具名大寫函數，按通用 UI 與業務模組分類。只計宣告及 JSX 使用位置，迴圈實例、圖示變數、透過 link 產生的連結不重複展開。共用 33，業務 146。此表不代表每個條件都已觸發。

|檔案|組件|卡|Button|原生按鈕|a|圖示|表單|表|dialog|確認|折疊|
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
|APIKeys.tsx|業務 · CallOverview、APIKeyCalls、APIKeys|2|18|0|0|14|13|3|4|2|0|
|Brand.tsx|共用 · Brand|0|0|0|1|0|0|0|0|0|0|
|Centers.tsx|業務 · CenterNav、ServiceCatalog|1|1|1|1|3|1|1|0|0|0|
|ChainParameters.tsx|業務 · ChainParameters、BindingReport|0|2|0|0|0|3|0|0|0|2|
|ConfigFields.tsx|業務 · Property、SceneTagsField、OverviewFields、ServiceFields|0|0|1|0|1|6|0|0|0|0|
|DatasetCatalog.tsx|業務 · Filters、SampleView、SampleButton、DatasetForm、DatasetCatalog|8|9|1|0|10|24|4|0|1|1|
|DateInput.tsx|共用 · DateInput|0|0|6|0|3|1|0|0|0|0|
|DesignMarkdown.tsx|業務 · DesignMarkdown|0|3|0|1|2|2|0|0|0|0|
|EffectPreviewLayout.tsx|業務 · EffectPreviewLayout|0|5|0|0|6|0|0|0|0|0|
|EffectResult.tsx|業務 · RuleEffectResults、UnitOutcomes、TopicPreviewResults、TopicEffectPreview|1|2|0|0|1|3|0|0|0|2|
|FixedQueryInputs.tsx|業務 · FixedQueryInputs|0|0|0|0|0|0|0|0|0|0|
|ManagementMetrics.tsx|共用 · StatusRing、ManagementMetrics|0|0|1|0|1|0|0|0|0|0|
|Motion.tsx|共用 · AnimatedNumber|0|0|0|0|0|0|0|0|0|0|
|OperatorChainEditor.tsx|業務 · OperatorChainEditor|0|5|1|0|0|3|0|0|0|1|
|OperatorReview.tsx|業務 · OperatorReview|0|4|2|0|4|19|0|0|0|3|
|PagingFields.tsx|業務 · PagingFields|0|0|0|0|0|10|0|0|0|0|
|ParameterAssets.tsx|業務 · ParameterAssets、DeleteParameter|1|4|0|0|4|14|1|1|1|0|
|PiAgentActivity.tsx|業務 · PiAgentActivity|0|0|0|0|0|0|0|0|0|0|
|Preview.tsx|業務 · ParameterInputs、ResultsTable、SceneDataPreview|0|3|0|0|2|6|1|0|0|1|
|ProcessedDatasets.tsx|業務 · ProcessedDatasetCard、ProcessedDatasets、VerificationSummary、NumberCheckSummary、RecomputeSummary|0|0|0|0|0|0|1|0|0|7|
|Resources.tsx|業務 · ResourceList、NewRuleConfiguration、ResourceDelete、ResourceEditor、EditorBody、DependencySummary、ConfigHumanSummary、ComparisonHumanSummary、CandidateHumanSummary、Versions|14|14|1|2|8|13|2|1|5|4|
|ResultTables.tsx|業務 · ResultTables、ResultList、RegisterTable、ResultDetail、RegistrationFields、ReinferProposal、RegistrationGrants|7|8|0|0|2|19|5|0|4|0|
|RuleConfigurationFlow.tsx|業務 · RuleProducts、StatementQualifications、AssertionQualifications、RuleSteps、RuleAssertions、RuleStatements、ConclusionRuleScopes、RuleDraftReuse、RuleConfigurationFlow|3|10|1|0|2|6|0|1|0|10|
|RuleEditor.tsx|業務 · TypedValue、ConditionPreview、ConditionEditor、ConditionJoin、ConditionRows、CandidateValue、ConditionLeaf、FieldSelect、ActionEditor、ColumnEditor、ParameterEditor、DerivedFieldEditor、ConstraintEditor|0|4|0|0|1|26|1|0|0|0|
|RuleScopeReview.tsx|業務 · RuleScopeReview、RuleTrial|0|3|0|0|1|6|0|0|0|3|
|RuleSummary.tsx|業務 · RuleSummary|0|0|0|0|0|0|0|0|0|0|
|SceneFields.tsx|業務 · SceneAnalysis、DatasetCondition、DatasetFilterValues、DatasetAPIInputFilters、DatasetSourceTargetFields、SceneDatasets、RuleDatasetPicker、SceneAgentRules|1|19|0|3|3|16|0|2|0|0|
|SceneLocalParameters.tsx|業務 · LocalBindingDialog、SceneLocalParameters|1|4|0|0|2|4|0|1|1|0|
|SceneParameters.tsx|業務 · TextValueMap、FieldBoundParameter、FieldParameterRow、SceneParameters、InputParameterPicker、DatasetParameterCard|1|10|0|0|2|9|1|3|0|0|
|Sources.tsx|業務 · HaierAuthorizationLink、SourceTestError、Sources、SourceRoute、SourceList、SourceRow、ConnectionForm、DatabaseConnectionFields、APIConnectionFields、CreateSourceDialog、SourceCreate、EditSource、DeleteSource、ChangeSourceStatus、SourceDetail、SourceDatasetsCard、GenerateNotes|6|11|0|1|11|22|3|2|2|0|
|StructuredRules.tsx|業務 · StructuredRules|1|0|0|0|0|3|0|0|0|2|
|Studio.tsx|業務 · StageIcon、Library、TrialResult、Versions、Drafts、Editor、Runs、Studio|8|15|1|0|9|21|7|0|2|5|
|TopicAPIDocument.tsx|業務 · ResponseFields、ParameterTable、DocumentContent、TopicAPIDocumentPanel、SharedTopicAPIDocument|4|5|0|2|5|2|2|0|0|0|
|TopicConclusion.tsx|業務 · ConclusionText、ConclusionTable、EvidenceRows、TopicConclusion|0|0|0|0|1|0|1|0|0|1|
|TopicFields.tsx|業務 · TopicOverview、UnitCardContent、UnitCardDetails、TopicUnitConfiguration|1|6|0|1|3|11|0|1|0|1|
|TopicOutputs.tsx|業務 · TopicOutputs|1|0|0|0|0|1|0|0|0|0|
|VersionSwitch.tsx|業務 · VersionSwitch|0|8|0|0|2|1|0|1|0|1|
|Visualization.tsx|共用 · ComparisonChart|0|1|0|0|2|0|0|0|0|0|
|WorkspaceAdmin.tsx|業務 · Users、OwnerTransfer、FieldChoices、ActivityLogs、AuditLogs|3|11|2|0|5|6|2|3|2|1|
|main.tsx|業務 · App、AccountMenu、ReleasePublisher、VersionIndex|6|3|0|3|9|3|1|0|0|1|
|previewProcessing.tsx|業務 · PreviewProcessingNotice|0|0|0|0|0|0|0|0|0|0|
|ui.tsx|共用 · Button、DialogHeading、ConfirmDialog、ConfirmAction、OrderButtons、Tabs、Card、PageHead、Badge、ProgressSpinner、Loading、ErrorNotice、Success、Guidance、IssueList、Empty、TableScroll、TextInput、TextArea、SearchInput、Select、JsonField、InfoPairs、Status、JsonView、AddButton、RemoveButton|0|8|2|0|16|5|0|1|0|0|
|合計|使用位置|70|196|20|15|135|279|36|21|20|46|

## 2026-12-16 完成紀錄

[前後對照、錄影和原圖](output/playwright/vibrant/index.html) · [本機資料源管理](http://127.0.0.1:18080/sources) · [部署健康檢查](http://127.0.0.1:18080/healthz)

|範圍|結果|計數口徑|
|---|---|---|
|路由|40 個邏輯入口|21 個選單頁，另有結論服務清單、5 個新增入口、5 個詳情模式、6 個相容／轉址入口、根路徑與分享文件。作用域前綴、Tab、任意代碼及 404 不重複計入路由數。|
|主要頁面|21 個均改造並開啟檢查|6 個導覽群組。透過共用組件和各模組的 JSX 或專屬樣式更新。相容入口和不同資料狀態列在下方。|
|組件|33 個共用、146 個業務|以原始碼清冊的定義為準，包含未掛載的舊組件。組件總數與實際修改的檔案數分開計算。|
|頁面及狀態|100 組 × 8 種尺寸，共 800 次 DOM 量測|69 組入口、頁籤與身分，11 組有資料的目錄及設計器，8 組版本、複製和失效狀態，7 組草稿及試算，5 組篩選、證據、契約和離線。|
|卡片與圖表|桌面 100 組共 190 個卡片外框、787 個指標／算子／編輯項目、12 個圖形實例|按頁面重複渲染計數。實作為啟用狀態環、呼叫計數比較、報告完成率比較。保留每張表的原始明細。|
|彈窗與抽屜|45 個流程 × 5 種尺寸，共 225 次檢查，另有一套行動導覽抽屜|共 21 處原生 dialog 宣告，涵蓋共用確認框。20 處有實際打開的對應畫面。另於資料集和流程草稿分別驗證刪除確認，列入上面的 800 次，不重複加總。|
|交付圖像|31 組前後對照、219 張改造後截圖、1 段 WebM|改造後共 156 張 1920 × 1080、10 張 768 × 1024、53 張 390 × 844。其他尺寸有數值紀錄。|

### 設計、組件與動效

- 保留 React 19、TypeScript、Vite、React Markdown、Lucide、自有 UI、History 路由、Hook 與現有權限分派。未增加 npm 依賴，錄影僅使用本機 Playwright 的 FFmpeg 工具。沒有變更後端、請求契約、業務公式、登入方式、權限或資料來源。應用沿用原有簡體中文，這份驗收說明使用繁體中文。
- `theme.css` 統一畫布 #F5F7FB、白色表面、#101828 標題、#344054 正文與 #3563F6 主色。紫、青、橙作為輔色。成功、警告和風險使用深綠、赭色和紅色文字，配合狀態字、圖示與邊框。漸層限於品牌和圖表等局部元素。
- 使用系統中文無襯線字與等寬數字。輔助文字 12–13px、正文 14px、分組 16–17px、頁名 24–28px、報告 28–34px、指標 32–38px。字重 400–700，程式碼使用等寬字。Lucide 線寬 1.85，圖示按語意區分，圖示按鈕附名稱或提示。
- 4px 間距尺度，桌面內距 24px、卡片間距 16px、操作間距 8px。標籤、圖示、控制項、組合、卡片、彈窗的圓角依序為 6、8、10、12、16、20px。一般卡片採細框與 5% 陰影，浮層按高度增加陰影，聚焦另有外框。小型、常規與大型控制項分別為 32、40、48px。確認框寬 456px，表單依複雜度擴大，保留可捲動內容和獨立操作區。
- 同列卡片依最高內容撐高，換行後獨立。網格按容器和內容最小寬度分欄，常規項目 255px、算子 286px。編排容器達 880px 才並列工具庫。820px 以下導覽改用抽屜，680px 以下頁面和卡片內距收為 16px。行動版依任務改用卡片、分組換行或局部表格捲動。表單把欄名、控制項和校驗訊息分軌，避免提示將相鄰輸入框推高。
- `Motion.tsx`、`motion.css` 和主題共用時長。按下 80ms、懸停 140ms、切頁與頁籤 220ms、標題及抽屜 300ms、資料更新 420ms、圖表初繪 700ms、數字 900ms。指標逐項錯開 40ms。懸停上移 1px，按下縮至 0.98。長表只處理外框和互動項，不逐列播放進場。
- 保留原路由及表單實例。頁面使用 Web Animations 淡入，IntersectionObserver 觸發可見卡片，ResizeObserver 追蹤頁籤換行。數值以 requestAnimationFrame 插值，只改變顯示層，原始格式持續供複製、讀屏及列印使用。跳過識別碼、版本、非數字及不安全精度。切換和卸載清除前一動畫、計時器或觀察器。列印與減少動效偏好直接顯示終值。
- `ManagementMetrics` 將同一清單的啟用狀態畫成比例環，分母為零時不畫。呼叫概況依工作區和主題合計介面既有的呼叫、超時與限流計數，P95 及成功率保留逐列原值。報告只在有明確對象、同口徑「完成率」和 2–12 筆可比較資料時附加圖表。原表、順序、精度、單位、業務文字及證據保留。資料不足或口徑混合就沿用原表。

### 分區實作與驗證

|模組|本次處理|實際檢查與邊界|
|---|---|---|
|登入與外框|品牌圖示、資訊層級、麵包屑、導覽選中條、折疊側欄、手機抽屜與焦點管理|匿名、兩種角色、無權限、舊入口、未知頁、登出、Esc、抽屜開啟時背景不可聚焦、跨斷點恢復|
|資料源、目錄|指標環、類型圖示、最近測試與動作分組、清單搜尋、資料集卡與血緣|MySQL、Oracle、HTTP 設定、過長名稱、無匹配、建立及篩選測試定義、欄位預覽、修訂、失效與刪除確認|
|單元、規則|欄位群組、資料範圍、參數綁定、規則草稿、重用、試算與發布核對分區|批量新增、解除綁定、切換映射、排序及還原、展開收合、衝突選擇、Oracle 試算、跨來源計算與撤銷|
|主題、結論服務|編輯和預覽的比例、放大閱讀、返回編輯、報告表格、證據、版本與接口文件|門店、預算、跨來源報告，版本比較與恢復檢查、證據、契約、複製編碼、列印媒體、保留未存欄位|
|算子中心|依階段區分圖示與色彩，卡片對齊，步驟與參數並列，版本比較|清單、搜尋、階段、無結果、自訂和組合設計、版本勾選與取消、聯動試算|
|加工與偵錯|工具庫、編輯欄、節點、試算與執行統計|臨時流程的保存、編輯、調試、重播入口、刪除確認、拖放、同步及背景試算、失敗篩選和展開記錄|
|資料服務|目錄契約、輸出、日期浮層、授權列表、操作欄與明細|新建授權框未送出，日期跨月及鍵盤輸入、參數編輯、刪除確認、雙層呼叫詳情|
|管理|成員資產、角色與狀態、呼叫統計、審計和日誌篩選|角色和停用確認、移交選擇、指標逐列加總核對、兩個日誌皆由 50 載入至 100 行、不同角色的直接連結|

### 核心檔案


對照本輪開始時的 frontend/src 快照，新增 3 個實作檔，修改 36 個實作檔。另調整品牌與入口兩檔，新增一個測試檔和本清冊。保留原工作區中的其他修改。

- 新增 [Motion.tsx](frontend/src/Motion.tsx)、[Visualization.tsx](frontend/src/Visualization.tsx)、[motion.css](frontend/src/motion.css)、[介面回歸測試](frontend/e2e/interface.spec.ts) 和 `UI_REFACTOR_CHECKLIST.md`。
- 入口和品牌包含 [index.html](frontend/index.html)、[favicon.svg](frontend/favicon.svg)。
- 主題與模組樣式涵蓋 [centers.css](frontend/src/centers.css)、[editor.css](frontend/src/editor.css)、[management.css](frontend/src/management.css)、[shell.css](frontend/src/shell.css)、[styles.css](frontend/src/styles.css)、[theme.css](frontend/src/theme.css)、[topic.css](frontend/src/topic.css)。
- 應用、共用和業務組件涵蓋 [APIKeys.tsx](frontend/src/APIKeys.tsx)、[Centers.tsx](frontend/src/Centers.tsx)、[ConfigFields.tsx](frontend/src/ConfigFields.tsx)、[DatasetCatalog.tsx](frontend/src/DatasetCatalog.tsx)、[DateInput.tsx](frontend/src/DateInput.tsx)、[DesignMarkdown.tsx](frontend/src/DesignMarkdown.tsx)、[EffectPreviewLayout.tsx](frontend/src/EffectPreviewLayout.tsx)、[EffectResult.tsx](frontend/src/EffectResult.tsx)、[ManagementMetrics.tsx](frontend/src/ManagementMetrics.tsx)、[OperatorReview.tsx](frontend/src/OperatorReview.tsx)、[ParameterAssets.tsx](frontend/src/ParameterAssets.tsx)、[Preview.tsx](frontend/src/Preview.tsx)、[ProcessedDatasets.tsx](frontend/src/ProcessedDatasets.tsx)、[Resources.tsx](frontend/src/Resources.tsx)、[RuleConfigurationFlow.tsx](frontend/src/RuleConfigurationFlow.tsx)、[RuleScopeReview.tsx](frontend/src/RuleScopeReview.tsx)、[SceneFields.tsx](frontend/src/SceneFields.tsx)、[SceneLocalParameters.tsx](frontend/src/SceneLocalParameters.tsx)、[SceneParameters.tsx](frontend/src/SceneParameters.tsx)、[Sources.tsx](frontend/src/Sources.tsx)、[Studio.tsx](frontend/src/Studio.tsx)、[TopicAPIDocument.tsx](frontend/src/TopicAPIDocument.tsx)、[TopicConclusion.tsx](frontend/src/TopicConclusion.tsx)、[TopicFields.tsx](frontend/src/TopicFields.tsx)、[TopicOutputs.tsx](frontend/src/TopicOutputs.tsx)、[VersionSwitch.tsx](frontend/src/VersionSwitch.tsx)、[WorkspaceAdmin.tsx](frontend/src/WorkspaceAdmin.tsx)、[main.tsx](frontend/src/main.tsx)、[ui.tsx](frontend/src/ui.tsx)。

### 實測、修正及重測

|項目|實際結果|
|---|---|
|建置與部署|Podman 中執行 `npm run build` 通過。以專案的 `scripts/rulehub-compose build rulehub` 重新建置，再以 `up -d --no-deps --no-build --force-recreate rulehub` 僅替換應用。未啟動舊資料庫。現有 18080 埠的健康檢查回傳 ready，入口使用 `index-SComBmcy.js` 與 `index-D0lhJaE0.css`。|
|TypeScript|含 e2e 的 `npm run typecheck`、建置內的 `tsc --noEmit` 通過。|
|Lint|package.json 沒有 lint 指令，專案未配置 ESLint。未執行專用 Lint。`git diff --check -- frontend` 通過，這項檢查只處理差異格式。|
|功能測試|Node 結論 HTML 測試 5/5。Playwright 選定回歸 21/21，含 17 個瀏覽器案例與 4 個純邏輯案例。分兩批執行，先跑 centers、control-layout、interface、oracle-rule-review 共 14 項，再跑 operator-review 的通用算子、scene-dataset-removal 及 topic-unit-picker 的三項安全案例共 7 項。新增的 5 個介面測試包括在 21 項中。|
|渲染|本機 Chrome 無頭模式，Playwright 使用本機已配置的測試登入。尺寸為 1920 × 1080、1680 × 1050、1440 × 900、1366 × 768、1280 × 800、1024 × 768、768 × 1024、390 × 844。每個狀態載入後依序改變視窗大小，並非 800 次獨立登入。|
|幾何|800 次量測合計 2,010 對同列卡片、6,194 對同行控制項，未測得邊界差異大於 1 CSS px、非預期整頁橫向捲動或選定組內的元素重疊。實測圖示中心、按鈕裁切、名稱、卡片內距、圖表尺寸、彈窗邊界，並檢視截圖。詳見下方量測口徑。|
|互動|11 組互動檢查均通過。包含滑鼠懸停和按下、欄位焦點與驗證、日曆、下拉、鍵盤、提示、選單、抽屜、圖例、篩選與載入更多、版本選取、編輯和列印、調序與減少動效。額外操作涵蓋複製成功訊息、斷網後重試、登出及快速切換。|
|動效實測|最終部署的比例環取樣有 39 個不同顯示值，最終切換為 100% 與 0%。條圖初繪時量到約 0.735 倍寬，結束後 transform 回到 none。三筆報告完成率與明細逐項相符。一次約 1.6 秒的導覽到日誌取樣共 97 幀，平均 59 FPS，P95 間隔 16.8ms，最長 33.4ms。這是該次本機取樣。|
|降級與列印|快速連續切換五次圖例後所選指標正確，無殘留圖表動畫。鍵盤 Tab 能顯示圖表提示。減少動效時呼叫概況和新增資料源框均沒有執行中的動畫。Chrome 列印媒體下無頂欄、載入圖示、圖表入場動畫和頁面橫向溢出。|
|驗收檔案|Chrome 載入本機對照頁，逐組切換 31 組圖片，驗證 219 張改造後圖片解碼、滑桿鍵盤操作、分組切換、390／768／1440px 寬度與影片播放。|

**驗證過程中的修正**

1. 首輪發現資料源詳情的搜尋與刷新、規則草稿的折疊與新增按鈕相差 8px。統一同組大小，將多行提示移至獨立軌道，重跑八種尺寸。
2. 日期按鈕的圖示中心曾偏離 1.45px，改用格線置中。輸入框內建的觸發按鈕與輸入框共用空間，按複合控制項檢查。日曆上下月、方向鍵、Enter、Esc 與手機短視窗再測。
3. 生產 CSS 將部分毫秒數壓縮為秒，初版插值提前結束。修正時間解析，新增正式建置數字中間幀與最終值回歸測試。提示層、短視窗操作列和拖放目標亦經修正及重測。
4. 額外實測了不同修訂衝突的保留／重載選擇、內層版本下線確認、局部參數解除綁定、重播載入。斷網限於單一測試瀏覽器，恢復連線後原頁重試成功。

**驗收邊界**

- **已完成且已驗證**　上表、下方各狀態和彈窗記錄列出的版面與操作。未登入的會話查詢回傳預期 401，失效資源、離線及測試修訂衝突均為刻意觸發。樣本中未見未處理的頁面腳本異常。
- **已修改但未實際驗證**　樣式涵蓋未觸發的條件式元件，例如簽發後單次顯示的憑據、有效分享頁、特定後端錯誤或長時間處理結果。未對每個動態資料值及每種操作排列作逐一人工認證。
- **未完成的驗證**　未執行完整後端測試、需要發布或依賴替代資料的其他測試、真機、Safari、Firefox、讀屏軟體、全面 WCAG 稽核、硬體印表機或長時間效能測試。列印採瀏覽器媒體模擬。沒有將這些項目標為通過。
- **資料、權限與操作限制**　當前 API Key 都已撤銷，三個主題無有效分享連結，無可停用的算子版本。未為測試簽發、重設、撤銷憑據或產生分享，未切換至正式 IAM。既有資產的發布、下線、刪除、停用、移交、修改他人權限、恢復或切換版本只做到檢查或取消。資料源連接表單未提交新來源。測試使用既有實例和正常登入，臨時定義、參數、副本、修訂測試單元及流程草稿依建立順序反向清理，只刪除本輪自行建立的測試資產。試算與審計記錄照常保留。
- **既有狀態**　沒有獨立 Dashboard，使用操作日誌的真實近 24 小時呼叫概況。報告在主題預覽。舊結果表入口會轉至資料源，未掛載的舊登記表單無法走訪。現有 UI 沒有通用表頭排序、單選鈕、獨立圖表比例縮放或全域 Toast 入口，使用原有規則排序、選項、整體預覽放大和行內回饋。專案也未配置前端 Lint。
- **本次未解決的問題**　已執行範圍內沒有已知尚未修正的版面或互動失敗。Vite 對主 JS 超過 500 kB 提示警告，最終為 700.23 kB，gzip 後為 224.18 kB。未調高警告門檻或變更載入架構。未驗證分支仍有風險。

### 畫面與量測原始紀錄

[後台](output/playwright/vibrant/after/sources.png) · [主題報告](output/playwright/vibrant/after/report-retail.png) · [呼叫儀表板](output/playwright/vibrant/after/logs.png) · [表單彈窗](output/playwright/vibrant/after/dialog.png) · [導覽抽屜](output/playwright/vibrant/after/drawer.png) · [手機](output/playwright/vibrant/after/sources-390.png) · [手機報告](output/playwright/vibrant/after/report-phone.png) · [互動錄影](output/playwright/vibrant/after/rule-hub.webm)

本機交付目錄為 `output/playwright/vibrant/`，沿用專案忽略設定。截圖含測試工作區與識別資訊，請在本機查閱。原始量測在 `after/` 下的 `audit.json`、`studio.json`、`post.json`、`flows.json`、`states.json`、`interactions.json` 和 `dialogs*.json`。視覺證據用實際頁面擷取，不回填至應用。

量測採用 DOMRect、Computed Style 和元素可見性。對指定卡片群組內同列的項目比較頂底、間距與相交，對表單列、工具列和動作群組比較單行控制項本體的頂邊及高度。排除表格內允許局部捲動的儲存格、內嵌清除和日期按鈕、排序複合控制項及不同層的彈窗。彈窗檢查聚焦當前層，背景編輯操作列另在頁面矩陣量測。按鈕溢出容許 2px 邊框誤差，圖示中心容許 1px。數量是渲染後具有版面框的實例，包含視窗外可捲動內容與頁面重複項目。統計不能解讀為所有元素在每種狀態都逐一點擊。

### 逐頁量測

下表按 1920 × 1080 計算實例，末欄列出該狀態通過版面檢查的尺寸數。點擊狀態可開啟當時截圖。「項」含指標、算子卡及編輯項，「圖示」計按鈕內的 SVG，「欄」計 input、select、textarea，「圖」計圖表與比例環。權限、錯誤與舊連結的通過僅指預期畫面正常呈現。

|狀態／原圖|頁籤或分支|卡|項|按鈕|圖示|欄|表|圖|彈窗|尺寸|
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
|[登入](output/playwright/vibrant/after/login.png)|login|1|0|0|0|0|0|0|0|8/8|
|[資料源管理](output/playwright/vibrant/after/sources.png)|sources · 数据源管理|1|4|22|26|1|1|1|0|8/8|
|[資料集目錄](output/playwright/vibrant/after/datasets.png)|datasets|1|0|8|14|3|0|0|0|8/8|
|[分析單元](output/playwright/vibrant/after/scenes.png)|scenes|1|3|14|20|2|1|0|0|8/8|
|[規則配置](output/playwright/vibrant/after/rule-configurations.png)|rule-configurations|1|3|11|17|1|1|0|0|8/8|
|[分析主題](output/playwright/vibrant/after/topics.png)|topics|1|3|14|20|1|1|0|0|8/8|
|[版本記錄](output/playwright/vibrant/after/versions.png)|versions|1|0|7|13|3|1|0|0|8/8|
|[內建算子](output/playwright/vibrant/after/operators.png)|operators|1|75|7|13|2|0|0|0|8/8|
|[自訂算子](output/playwright/vibrant/after/custom-operators.png)|custom-operators|2|0|7|13|18|1|0|0|8/8|
|[組合算子](output/playwright/vibrant/after/compositions.png)|compositions|2|0|7|13|15|1|0|0|8/8|
|[算子測試](output/playwright/vibrant/after/operator-tests.png)|operator-tests|0|0|7|13|0|0|0|0|8/8|
|[算子版本](output/playwright/vibrant/after/operator-versions.png)|operator-versions|1|0|7|13|32|1|0|0|8/8|
|[加工流程](output/playwright/vibrant/after/flows.png)|flows|1|0|7|13|0|0|0|0|8/8|
|[視覺化編排](output/playwright/vibrant/after/designer.png)|designer|0|0|7|13|0|0|0|0|8/8|
|[執行調試](output/playwright/vibrant/after/debug.png)|debug|0|0|7|13|0|0|0|0|8/8|
|[執行記錄](output/playwright/vibrant/after/runs.png)|runs|1|3|7|13|2|1|0|0|8/8|
|[資料目錄](output/playwright/vibrant/after/service-catalog.png)|service-catalog|1|0|10|16|1|1|0|0|8/8|
|[參數與輸出契約](output/playwright/vibrant/after/parameter-assets.png)|parameter-assets · 统一参数|1|0|8|14|1|0|0|0|8/8|
|[版本與發布](output/playwright/vibrant/after/service-versions.png)|service-versions|1|0|7|13|2|1|0|0|8/8|
|[服務授權](output/playwright/vibrant/after/api-keys.png)|api-keys|1|0|42|14|2|1|0|0|8/8|
|[成員管理](output/playwright/vibrant/after/members.png)|members|1|0|11|15|2|1|0|0|8/8|
|[操作日誌](output/playwright/vibrant/after/logs.png)|logs|1|3|65|65|3|2|1|0|8/8|
|[新增資料源](output/playwright/vibrant/after/sources-new.png)|sources-new|1|0|10|14|10|0|0|0|8/8|
|[MySQL 詳情](output/playwright/vibrant/after/source-mysql.png)|source-mysql|3|0|21|18|1|1|0|0|8/8|
|[Oracle 詳情](output/playwright/vibrant/after/source-oracle.png)|source-oracle|3|0|29|18|1|1|0|0|8/8|
|[建立基礎資料集](output/playwright/vibrant/after/datasets-base.png)|datasets-base|2|2|10|17|7|0|0|0|8/8|
|[建立篩選資料集](output/playwright/vibrant/after/datasets-filter.png)|datasets-filter|2|2|10|17|6|0|0|0|8/8|
|[新增分析單元](output/playwright/vibrant/after/scene-new.png)|scene-new · 基本信息|2|0|15|19|7|0|0|0|8/8|
|[單元基本資訊](output/playwright/vibrant/after/scene-overview.png)|scene-overview · 基本信息|2|0|20|23|8|1|0|0|8/8|
|[單元資料範圍](output/playwright/vibrant/after/scene-scope.png)|scene-scope · 数据范围|4|3|31|33|12|1|0|0|8/8|
|[單元統一參數](output/playwright/vibrant/after/scene-parameters.png)|scene-parameters · 统一参数|2|3|22|25|3|1|0|0|8/8|
|[單元版本入口](output/playwright/vibrant/after/scene-versions.png)|scene-versions · 基本信息|2|0|23|24|8|1|0|1|8/8|
|[舊版邏輯連結](output/playwright/vibrant/after/scene-logic.png)|scene-logic|4|7|59|46|25|0|0|0|8/8|
|[舊版樣式連結](output/playwright/vibrant/after/scene-style.png)|scene-style|4|7|59|46|25|0|0|0|8/8|
|[新建規則](output/playwright/vibrant/after/rule-new.png)|rule-new|1|0|8|13|1|0|0|0|8/8|
|[綁定分析單元](output/playwright/vibrant/after/rule-bound.png)|rule-bound|1|0|8|13|1|0|0|0|8/8|
|[規則編輯](output/playwright/vibrant/after/rule.png)|rule|4|7|59|46|25|0|0|0|8/8|
|[規則版本入口](output/playwright/vibrant/after/rule-versions.png)|rule-versions|4|7|64|47|25|0|0|1|8/8|
|[新建主題](output/playwright/vibrant/after/topic-new.png)|topic-new · 基本信息|3|0|15|18|5|0|0|0|8/8|
|[主題基本資訊](output/playwright/vibrant/after/topic-overview.png)|topic-overview · 基本信息|3|0|20|22|5|1|1|0|8/8|
|[主題單元配置](output/playwright/vibrant/after/topic-sections.png)|topic-sections · 单元配置|2|1|20|23|3|1|1|0|8/8|
|[門店明細報告](output/playwright/vibrant/after/report-retail.png)|report-retail · 对外输出|2|0|18|21|1|1|1|0|8/8|
|[預算月報](output/playwright/vibrant/after/report-budget.png)|report-budget · 对外输出|2|0|18|21|1|1|1|0|8/8|
|[跨來源報告](output/playwright/vibrant/after/report-cross.png)|report-cross · 对外输出|2|0|18|21|1|1|0|0|8/8|
|[主題介面文件](output/playwright/vibrant/after/topic-document.png)|topic-document · 接口文档|3|0|17|21|1|1|0|0|8/8|
|[主題版本入口](output/playwright/vibrant/after/topic-versions.png)|topic-versions · 基本信息|3|0|25|23|5|1|1|1|8/8|
|[結論服務](output/playwright/vibrant/after/services-conclusion.png)|services-conclusion|1|3|11|17|1|1|0|0|8/8|
|[新增結論服務](output/playwright/vibrant/after/service-new.png)|service-new · 基本信息|2|0|9|14|3|0|0|0|8/8|
|[服務基本資訊](output/playwright/vibrant/after/service-overview.png)|service-overview · 基本信息|2|0|11|16|3|0|0|0|8/8|
|[服務綁定](output/playwright/vibrant/after/service-bindings.png)|service-bindings · 服务绑定|2|1|12|17|1|0|0|0|8/8|
|[服務版本歷史](output/playwright/vibrant/after/service-history.png)|service-history · 版本历史|1|0|12|17|0|1|0|0|8/8|
|[輸出契約](output/playwright/vibrant/after/output-contract.png)|output-contract · 输出契约|1|0|10|16|1|1|0|0|8/8|
|[新建自訂算子](output/playwright/vibrant/after/custom-new.png)|custom-new|0|0|7|13|0|0|0|0|8/8|
|[新建組合算子](output/playwright/vibrant/after/combo-new.png)|combo-new|0|0|7|13|0|0|0|0|8/8|
|[新建編排](output/playwright/vibrant/after/designer-new.png)|designer-new|0|0|7|13|0|0|0|0|8/8|
|[工作區相容路徑](output/playwright/vibrant/after/workspace-alias.png)|workspace-alias · 数据源管理|1|4|22|26|1|1|1|0|8/8|
|[舊結果表轉址](output/playwright/vibrant/after/result-alias.png)|result-alias · 数据源管理|1|4|22|26|1|1|1|0|8/8|
|[舊呼叫方路徑](output/playwright/vibrant/after/callers.png)|callers|1|0|42|14|2|1|0|0|8/8|
|[管理入口](output/playwright/vibrant/after/platform.png)|platform|1|0|42|14|2|1|0|0|8/8|
|[舊資料服務](output/playwright/vibrant/after/legacy-data.png)|legacy-data|1|0|7|13|0|0|0|0|8/8|
|[舊規則服務](output/playwright/vibrant/after/legacy-rule.png)|legacy-rule|1|0|7|13|0|0|0|0|8/8|
|[服務首頁](output/playwright/vibrant/after/services-root.png)|services-root|1|3|11|17|1|1|0|0|8/8|
|[分享連結失效](output/playwright/vibrant/after/share-invalid.png)|share-invalid|1|0|0|0|0|0|0|0|8/8|
|[未知頁面](output/playwright/vibrant/after/not-found.png)|not-found|1|0|7|13|0|0|0|0|8/8|
|[一般帳號 · 服務授權](output/playwright/vibrant/after/user-api-keys.png)|user-api-keys|1|0|6|11|0|0|0|0|8/8|
|[一般帳號 · 成員管理](output/playwright/vibrant/after/user-members.png)|user-members|1|0|6|11|0|0|0|0|8/8|
|[一般帳號 · 日誌](output/playwright/vibrant/after/user-logs.png)|user-logs|1|0|6|11|0|0|0|0|8/8|
|[一般帳號 · 資料源](output/playwright/vibrant/after/user-sources.png)|user-sources · 数据源管理|1|3|7|12|1|0|0|0|8/8|
|[一般帳號 · 算子](output/playwright/vibrant/after/user-operators.png)|user-operators|1|75|6|11|2|0|0|0|8/8|
|[資料集清單](output/playwright/vibrant/after/studio-catalog.png)|studio-catalog|1|0|8|14|3|1|0|0|8/8|
|[資料集詳情](output/playwright/vibrant/after/studio-detail.png)|studio-detail|2|0|10|14|1|1|0|0|8/8|
|[篩選後血緣](output/playwright/vibrant/after/studio-filtered.png)|studio-filtered|2|0|10|14|1|1|0|0|8/8|
|[建立新修訂](output/playwright/vibrant/after/studio-revision.png)|studio-revision|3|2|13|18|37|1|0|0|8/8|
|[基於上游篩選](output/playwright/vibrant/after/studio-filter.png)|studio-filter|4|2|15|20|37|1|0|0|8/8|
|[刪除修訂確認](output/playwright/vibrant/after/studio-remove.png)|studio-remove|2|0|12|14|1|1|0|1|8/8|
|[有資料的編排](output/playwright/vibrant/after/studio-designer.png)|studio-designer|3|75|95|97|15|0|0|0|8/8|
|[調試輸入](output/playwright/vibrant/after/studio-debug.png)|studio-debug|3|75|95|97|15|0|0|0|8/8|
|[算子試算](output/playwright/vibrant/after/studio-tests.png)|studio-tests|3|75|95|97|15|0|0|0|8/8|
|[單步設計](output/playwright/vibrant/after/studio-custom.png)|studio-custom|3|13|35|35|16|0|0|0|8/8|
|[組合設計](output/playwright/vibrant/after/studio-combo.png)|studio-combo|3|13|36|36|16|0|0|0|8/8|
|[複製主題編碼](output/playwright/vibrant/after/topic-copy.png)|topic-copy · 接口文档|3|0|17|21|1|1|0|0|8/8|
|[單元差異](output/playwright/vibrant/after/unit-diff.png)|unit-diff · 基本信息|5|0|25|24|9|1|0|1|8/8|
|[單元恢復檢查](output/playwright/vibrant/after/unit-check.png)|unit-check · 基本信息|6|0|26|24|9|1|0|1|8/8|
|[主題差異](output/playwright/vibrant/after/topic-diff.png)|topic-diff · 基本信息|6|0|26|23|6|1|1|1|8/8|
|[主題恢復檢查](output/playwright/vibrant/after/topic-check.png)|topic-check · 基本信息|7|0|27|23|6|1|1|1|8/8|
|[服務版本差異](output/playwright/vibrant/after/service-diff.png)|service-diff · 版本历史|4|0|14|17|1|1|0|0|8/8|
|[資料集失效](output/playwright/vibrant/after/unavailable-dataset.png)|unavailable-dataset|0|0|7|13|0|0|0|0|8/8|
|[主題不可用](output/playwright/vibrant/after/unavailable-topic.png)|unavailable-topic|0|0|8|13|0|0|0|0|8/8|
|[試算結果](output/playwright/vibrant/after/trial-result.png)|trial-result|4|75|97|99|15|2|0|0|8/8|
|[流程草稿清單](output/playwright/vibrant/after/flow-list.png)|flow-list|1|0|8|13|0|1|0|0|8/8|
|[刪除草稿確認](output/playwright/vibrant/after/flow-cancel.png)|flow-cancel|1|0|10|13|0|1|0|1|8/8|
|[編輯流程](output/playwright/vibrant/after/flow-edit.png)|flow-edit|3|75|97|99|15|0|0|0|8/8|
|[展開執行記錄](output/playwright/vibrant/after/run-open.png)|run-open|1|3|7|13|2|1|0|0|8/8|
|[載入重播設定](output/playwright/vibrant/after/flow-replay.png)|flow-replay|3|75|97|99|15|0|0|0|8/8|
|[調試已存流程](output/playwright/vibrant/after/flow-debug.png)|flow-debug|3|75|97|99|15|0|0|0|8/8|
|[歷史版本篩選](output/playwright/vibrant/after/filter-versions.png)|filter-versions|1|0|7|13|3|1|0|0|8/8|
|[失敗記錄篩選](output/playwright/vibrant/after/filter-runs.png)|filter-runs|1|3|7|13|2|1|0|0|8/8|
|[展開結論證據](output/playwright/vibrant/after/evidence.png)|evidence · 对外输出|2|0|18|21|1|1|1|0|8/8|
|[資料目錄契約](output/playwright/vibrant/after/catalog-doc.png)|catalog-doc|4|0|11|17|2|2|0|0|8/8|
|[離線錯誤與重試](output/playwright/vibrant/after/offline.png)|offline|1|0|8|13|3|0|0|0|8/8|
|合計|100 組|190|787|2196|2407|559|58|12|9|800/800|

### 逐彈窗量測

以下 45 個流程逐一開啟、調整視窗、檢查彈窗本體與各區域溢出、可見操作列位置及關閉。尺寸依序為 1920 × 1080、1280 × 800、768 × 1024、390 × 844、390 × 460。最後一個用於模擬可用高度縮短，未使用手機實體鍵盤。桌面及矮屏欄顯示彈窗實測寬高，單位為 CSS px，四捨五入至整數。

|流程／原圖|狀態代號|桌面|矮屏|尺寸|
|---|---|---:|---:|---:|
|[新增数据源](output/playwright/vibrant/after/dialog.png)|dialog|752 × 686|356 × 414|5/5|
|[编辑数据源](output/playwright/vibrant/after/source-modify.png)|source-modify|752 × 627|356 × 414|5/5|
|[停用数据源](output/playwright/vibrant/after/disable-source.png)|disable-source|456 × 209|356 × 198|5/5|
|[删除数据源](output/playwright/vibrant/after/remove-source.png)|remove-source|456 × 252|356 × 220|5/5|
|[新增参数](output/playwright/vibrant/after/parameter.png)|parameter|568 × 608|356 × 414|5/5|
|[新建 API Key](output/playwright/vibrant/after/key-new.png)|key-new|568 × 535|356 × 414|5/5|
|[授權呼叫記錄](output/playwright/vibrant/after/key-calls.png)|key-calls|1080 × 972|356 × 414|5/5|
|[调用详情](output/playwright/vibrant/after/call-log.png)|call-log|568 × 479|356 × 414|5/5|
|[审计日志详情](output/playwright/vibrant/after/audit-log.png)|audit-log|568 × 420|356 × 414|5/5|
|[名下資產清單](output/playwright/vibrant/after/asset.png)|asset|568 × 627|356 × 414|5/5|
|[设为管理员](output/playwright/vibrant/after/member-role.png)|member-role|456 × 209|356 × 177|5/5|
|[停用账号](output/playwright/vibrant/after/member-disable.png)|member-disable|456 × 209|356 × 177|5/5|
|[移交所属人](output/playwright/vibrant/after/transfer.png)|transfer|568 × 295|356 × 295|5/5|
|[批量添加数据集](output/playwright/vibrant/after/batch-data.png)|batch-data|568 × 395|356 × 395|5/5|
|[批量绑定「局部参数」](output/playwright/vibrant/after/local-bind.png)|local-bind|568 × 590|356 × 414|5/5|
|[逻辑规则草稿 1的数据集](output/playwright/vibrant/after/rule-bind.png)|rule-bind|568 × 424|356 × 414|5/5|
|[复用已发布规则](output/playwright/vibrant/after/rule-reuse.png)|rule-reuse|568 × 264|356 × 232|5/5|
|[添加单元](output/playwright/vibrant/after/unit-picker.png)|unit-picker|728 × 614|356 × 414|5/5|
|[发布分析单元](output/playwright/vibrant/after/scene-publish.png)|scene-publish|752 × 457|356 × 409|5/5|
|[分析单元版本](output/playwright/vibrant/after/scene-history.png)|scene-history|602 × 267|356 × 289|5/5|
|[停用分析单元](output/playwright/vibrant/after/scene-disable.png)|scene-disable|456 × 256|356 × 224|5/5|
|[删除分析单元](output/playwright/vibrant/after/scene-remove.png)|scene-remove|456 × 213|356 × 202|5/5|
|[发布规则配置](output/playwright/vibrant/after/rule-publish.png)|rule-publish|1024 × 972|356 × 414|5/5|
|[规则配置版本](output/playwright/vibrant/after/rule-history.png)|rule-history|602 × 413|356 × 414|5/5|
|[停用规则配置](output/playwright/vibrant/after/rule-disable.png)|rule-disable|456 × 256|356 × 224|5/5|
|[删除规则配置](output/playwright/vibrant/after/rule-remove.png)|rule-remove|456 × 213|356 × 202|5/5|
|[发布分析主题](output/playwright/vibrant/after/topic-publish.png)|topic-publish|752 × 785|356 × 414|5/5|
|[分析主题版本](output/playwright/vibrant/after/topic-history.png)|topic-history|602 × 361|356 × 414|5/5|
|[停用分析主题](output/playwright/vibrant/after/topic-disable.png)|topic-disable|456 × 256|356 × 224|5/5|
|[删除分析主题](output/playwright/vibrant/after/topic-remove.png)|topic-remove|456 × 213|356 × 202|5/5|
|[发布结论服务](output/playwright/vibrant/after/service-publish.png)|service-publish|752 × 520|356 × 414|5/5|
|[停用结论服务](output/playwright/vibrant/after/service-disable.png)|service-disable|456 × 256|356 × 224|5/5|
|[删除结论服务](output/playwright/vibrant/after/service-remove.png)|service-remove|456 × 234|356 × 202|5/5|
|[版本切換確認](output/playwright/vibrant/after/version-review.png)|version-review|602 × 465|356 × 414|5/5|
|[呼叫詳情 · 雙層彈窗](output/playwright/vibrant/after/nested-key.png)|nested-key|1080 × 479|356 × 414|5/5|
|[放弃未保存的改动？](output/playwright/vibrant/after/unsaved.png)|unsaved|456 × 209|356 × 177|5/5|
|[编辑参数](output/playwright/vibrant/after/parameter-edit.png)|parameter-edit|568 × 606|356 × 414|5/5|
|[为 PERIOD 添加统一参数](output/playwright/vibrant/after/scene-param.png)|scene-param|568 × 282|358 × 242|5/5|
|[取消映射確認](output/playwright/vibrant/after/mapping-raw.png)|mapping-raw|568 × 209|356 × 177|5/5|
|[切換欄位確認](output/playwright/vibrant/after/mapping-field.png)|mapping-field|568 × 209|356 × 177|5/5|
|[删除参数「页面验收文本参数」](output/playwright/vibrant/after/parameter-remove.png)|parameter-remove|456 × 230|356 × 220|5/5|
|[解绑并删除「局部参数 1」](output/playwright/vibrant/after/local-unbind.png)|local-unbind|456 × 230|356 × 198|5/5|
|[下线版本 v2](output/playwright/vibrant/after/version-retire.png)|version-retire|456 × 213|356 × 181|5/5|
|[保留表单并使用最新修订](output/playwright/vibrant/after/conflict-keep.png)|conflict-keep|456 × 234|356 × 202|5/5|
|[加载最新草稿](output/playwright/vibrant/after/conflict-read.png)|conflict-read|456 × 213|356 × 181|5/5|

其他入口另見 [刪除修訂確認](output/playwright/vibrant/after/studio-remove.png)、[刪除草稿確認](output/playwright/vibrant/after/flow-cancel.png)、[行動導覽抽屜](output/playwright/vibrant/after/drawer.png)、[日期面板](output/playwright/vibrant/after/date.png)、[選擇器](output/playwright/vibrant/after/dropdown.png)、[帳號選單](output/playwright/vibrant/after/account.png)、[圖表提示](output/playwright/vibrant/after/chart-tip.png)。

20 個 ConfirmAction 使用位置中，測到 13 處呼叫點。4 處屬未掛載的舊結果表，2 處依賴有效憑據，1 處依賴可停用的算子版本。獨立 dialog 宣告中的 1 處授權編輯視窗也依賴有效憑據。
