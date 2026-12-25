package main

import (
	"maps"
	"strings"
)

// webText is the web console's and the desktop alerts' text, one line per key, in the order of languages. It is merged
// into the catalogs at start, so T works on it. Keys the page looks up are checked against it by a test.
var webText = map[string][5]string{
	"cli.web.running": {"Web console: %s", "网页控制台：%s", "網頁控制台：%s", "Web コンソール: %s", "웹 콘솔: %s"},
	"cli.web.stopped": {"Web console: not running", "网页控制台：未运行", "網頁控制台：未執行", "Web コンソール: 停止中", "웹 콘솔: 실행 중 아님"},

	"web.alert.title":       {"New Slack message", "Slack 新消息", "Slack 新訊息", "Slack の新着メッセージ", "새 Slack 메시지"},
	"web.alert.titleN":      {"%d new messages", "%d 条新消息", "%d 則新訊息", "新着メッセージ %d 件", "새 메시지 %d개"},
	"web.alert.read":        {"Got it", "我知道了", "我知道了", "了解", "확인"},
	"web.alert.readAll":     {"Got all of these", "以上都知道了", "以上都知道了", "すべて了解", "모두 확인"},
	"web.alert.testWho1":    {"Alice", "林夏", "林夏", "佐藤", "김하나"},
	"web.alert.testText1":   {"This is a test. Is anyone using the staging environment right now?", "这是一条测试消息：测试环境现在有人在用吗？", "這是一則測試訊息：測試環境現在有人在用嗎？", "これはテストです。いまテスト環境を使っている人はいますか？", "테스트 메시지입니다. 지금 테스트 환경을 쓰는 사람이 있나요?"},
	"web.alert.testWho2":    {"Bob", "周远", "周遠", "鈴木", "이두리"},
	"web.alert.testText2":   {"Can the export file name include the date?", "导出接口的文件名能带上日期吗？", "匯出介面的檔名能帶上日期嗎？", "エクスポートのファイル名に日付を入れられますか？", "내보내기 파일 이름에 날짜를 넣을 수 있나요?"},
	"web.alert.testWho3":    {"Carol", "陈一", "陳一", "高橋", "박세나"},
	"web.alert.testText3":   {"Is tonight’s release still on?", "晚上的发布还按原计划吗？", "晚上的發布還按原計畫嗎？", "今夜のリリースは予定どおりですか？", "오늘 밤 배포는 예정대로인가요?"},
	"web.alert.testWho4":    {"Dan", "许澄", "許澄", "田中", "최네오"},
	"web.alert.testText4":   {"Thanks!", "谢谢！", "謝謝！", "ありがとうございます！", "감사합니다!"},
	"web.alert.more":        {"%d more", "还有 %d 条", "還有 %d 則", "ほか %d 件", "%d개 더 있음"},
	"web.alert.down":        {"Slack listener stopped", "Slack 监听已中断", "Slack 監聽已中斷", "Slack の受信が止まっています", "Slack 수신이 중단됨"},
	"web.alert.downHelp":    {"New messages are not arriving. Run /slack-autopilot start in your agent.", "现在收不到新消息。请在 Agent 里运行 /slack-autopilot start。", "現在收不到新訊息。請在 Agent 裡執行 /slack-autopilot start。", "新しいメッセージを受信できません。エージェントで /slack-autopilot start を実行してください。", "새 메시지를 받지 못합니다. 에이전트에서 /slack-autopilot start를 실행하세요."},
	"web.alert.unsupported": {"Desktop alerts need macOS.", "桌面弹窗目前只支持 macOS。", "桌面彈窗目前只支援 macOS。", "デスクトップ通知は macOS でのみ使えます。", "데스크톱 알림은 macOS에서만 지원됩니다."},

	"web.nav.drafts":   {"Drafts", "草稿", "草稿", "下書き", "초안"},
	"web.nav.messages": {"Messages", "消息", "訊息", "メッセージ", "메시지"},
	"web.nav.settings": {"Settings", "设置", "設定", "設定", "설정"},
	"web.nagStopped":   {"Reminders and auto-send are not running", "草稿提醒和自动发送未运行", "草稿提醒和自動傳送未執行", "リマインダーと自動送信は停止中", "알림과 자동 전송이 실행되지 않음"},
	"web.startHint":    {"Run /slack-autopilot start in your agent", "在 Agent 里运行 /slack-autopilot start", "在 Agent 裡執行 /slack-autopilot start", "エージェントで /slack-autopilot start を実行", "에이전트에서 /slack-autopilot start 실행"},

	"web.signedOut":     {"Open this page from the autopilot", "请从 autopilot 打开本页", "請從 autopilot 開啟本頁", "autopilot からこのページを開いてください", "autopilot에서 이 페이지를 여세요"},
	"web.signedOutHelp": {"Run this in a terminal to get a fresh sign-in link:", "在终端运行下面的命令，获取新的登录链接：", "在終端機執行下面的命令，取得新的登入連結：", "ターミナルで次を実行すると、新しいサインイン用リンクが開きます:", "터미널에서 다음을 실행하면 새 로그인 링크가 열립니다:"},
	"web.offline":       {"The web console stopped. Start the autopilot again to reconnect.", "网页控制台已停止，重新启动 autopilot 后会自动连上。", "網頁控制台已停止，重新啟動 autopilot 後會自動連上。", "Web コンソールが停止しました。autopilot を再起動すると再接続します。", "웹 콘솔이 중지되었습니다. autopilot을 다시 시작하면 연결됩니다."},

	"web.err.empty":     {"The reply is empty.", "回复内容是空的。", "回覆內容是空的。", "返信が空です。", "답장이 비어 있습니다."},
	"web.err.busyDraft": {"This draft is being sent or is with the agent. Try again when that is done.", "这条草稿正在发送或正由 Agent 处理，结束后再删。", "這則草稿正在傳送或正由 Agent 處理，結束後再刪。", "この下書きは送信中かエージェントが作業中です。終わってから削除してください。", "이 초안은 전송 중이거나 에이전트가 작업 중입니다. 끝난 뒤 삭제하세요."},
	"web.err.changed":   {"It changed in the meantime, so nothing was saved or sent. Check it before you try again.", "内容刚刚被更新过，这次没有保存或发送。请先确认再重试。", "內容剛剛被更新過，這次沒有儲存或傳送。請先確認再重試。", "その間に内容が変わったため、保存も送信もしていません。確認してからやり直してください。", "그사이 내용이 바뀌어 저장하거나 보내지 않았습니다. 확인한 뒤 다시 시도하세요."},

	"web.err.domain":      {"Enter a name such as slack.localhost: letters, digits, hyphens and dots only.", "请输入 slack.localhost 这样的域名，只能用字母、数字、连字符和点。", "請輸入 slack.localhost 這樣的網域，只能用字母、數字、連字號和點。", "slack.localhost のような名前を入力してください。使えるのは英数字、ハイフン、ドットだけです。", "slack.localhost 같은 이름을 입력하세요. 영문자, 숫자, 하이픈, 점만 쓸 수 있습니다."},
	"web.err.domainHTTPS": {"Browsers open %s names over HTTPS only, which this page does not support. Try one ending in .localhost.", "浏览器只用 HTTPS 打开 %s 域名，本页不支持。可以换成 .localhost 结尾的域名。", "瀏覽器只用 HTTPS 開啟 %s 網域，本頁不支援。可以換成 .localhost 結尾的網域。", "ブラウザは %s の名前を HTTPS でしか開きませんが、このページは対応していません。.localhost で終わる名前をお試しください。", "브라우저는 %s 이름을 HTTPS로만 여는데 이 페이지는 지원하지 않습니다. .localhost로 끝나는 이름을 써 보세요."},

	"web.rewritten":      {"The agent rewrote this reply while you were editing. Discard your changes to see it.", "你编辑期间 Agent 改写了这条回复，放弃修改后可查看新内容。", "你編輯期間 Agent 改寫了這則回覆，放棄修改後可查看新內容。", "編集中にエージェントがこの返信を書き直しました。変更を破棄すると表示されます。", "편집하는 동안 에이전트가 이 답장을 다시 썼습니다. 변경을 취소하면 볼 수 있습니다."},
	"web.search":         {"Search drafts", "搜索草稿", "搜尋草稿", "下書きを検索", "초안 검색"},
	"web.noDrafts":       {"No drafts to review", "没有待审核的草稿", "沒有待審核的草稿", "確認待ちの下書きはありません", "검토할 초안이 없습니다"},
	"web.noDraftsHelp":   {"Replies the agent writes for you appear here before they are sent.", "Agent 替你写的回复会先放在这里，由你确认后再发出。", "Agent 替你寫的回覆會先放在這裡，由你確認後再送出。", "エージェントが書いた返信は、送信前にここに表示されます。", "에이전트가 작성한 답장은 전송 전에 여기에 표시됩니다."},
	"web.noneHere":       {"Nothing here", "这里还没有内容", "這裡還沒有內容", "何もありません", "내용이 없습니다"},
	"web.pickDraft":      {"Select a draft", "选择一条草稿", "選擇一則草稿", "下書きを選択", "초안을 선택하세요"},
	"web.gone":           {"This draft is no longer here", "这条草稿已经不在了", "這則草稿已經不在了", "この下書きはもうありません", "이 초안은 더 이상 없습니다"},
	"web.goneEdit":       {"This draft is no longer in the list. Your text is kept here; copy it before you discard it.", "这条草稿已不在列表中。你写的内容还留在这里，放弃前请先复制。", "這則草稿已不在清單中。你寫的內容還留在這裡，放棄前請先複製。", "この下書きは一覧にありません。入力した内容はここに残っています。破棄する前にコピーしてください。", "이 초안은 목록에 더 이상 없습니다. 작성한 내용은 여기에 남아 있으니 취소하기 전에 복사하세요."},
	"web.sentEdit":       {"This reply was already sent. The text here was not; copy it before you discard it.", "这条回复已经发送。这里的内容没有发出，放弃前请先复制。", "這則回覆已經傳送。這裡的內容沒有送出，放棄前請先複製。", "この返信は送信済みです。ここにある内容は送信されていません。破棄する前にコピーしてください。", "이 답장은 이미 전송되었습니다. 여기 있는 내용은 전송되지 않았으니 취소하기 전에 복사하세요."},
	"web.next":           {"Next draft", "下一条草稿", "下一則草稿", "次の下書き", "다음 초안"},
	"web.showNewer":      {"Show the newer draft", "查看更新的草稿", "查看更新的草稿", "新しい下書きを表示", "새 초안 보기"},
	"web.reply":          {"Reply", "回复", "回覆", "返信", "답장"},
	"web.replyTo":        {"Reply to %s", "回复 %s", "回覆 %s", "%s への返信", "%s에게 답장"},
	"web.evidence":       {"Evidence", "依据", "依據", "根拠", "근거"},
	"web.context":        {"Context", "背景", "背景", "背景", "배경"},
	"web.openSlack":      {"Open in Slack", "在 Slack 中打开", "在 Slack 中開啟", "Slack で開く", "Slack에서 열기"},
	"web.send":           {"Send", "发送", "傳送", "送信", "전송"},
	"web.saveSend":       {"Save and send", "保存并发送", "儲存並傳送", "保存して送信", "저장 후 전송"},
	"web.sending":        {"Sending", "发送中", "傳送中", "送信中", "전송 중"},
	"web.save":           {"Save", "保存", "儲存", "保存", "저장"},
	"web.discard":        {"Discard changes", "放弃修改", "放棄修改", "変更を破棄", "변경 취소"},
	"web.skip":           {"Skip", "跳过", "略過", "スキップ", "건너뛰기"},
	"web.cancel":         {"Cancel", "取消", "取消", "キャンセル", "취소"},
	"web.task":           {"Hand to agent…", "交给 Agent 处理…", "交給 Agent 處理…", "エージェントに任せる…", "에이전트에게 맡기기…"},
	"web.taskTitle":      {"Hand this to the agent", "交给 Agent 处理", "交給 Agent 處理", "エージェントに任せる", "에이전트에게 맡기기"},
	"web.taskHelp":       {"The agent does the work the message asks for, then rewrites this reply. You still send it yourself.", "Agent 会先完成消息里要求的事，再改写这条回复，最后仍由你来发送。", "Agent 會先完成訊息裡要求的事，再改寫這則回覆，最後仍由你來傳送。", "エージェントが依頼された作業を行い、この返信を書き直します。送信は自分で行います。", "에이전트가 요청된 작업을 하고 이 답장을 다시 씁니다. 전송은 직접 합니다."},
	"web.taskNote":       {"Instruction (optional)", "补充说明（可不填）", "補充說明（可不填）", "指示（任意）", "지시 사항(선택)"},
	"web.taskStart":      {"Hand over", "交给 Agent", "交給 Agent", "任せる", "맡기기"},
	"web.taskActive":     {"The agent is working on this", "Agent 正在处理", "Agent 正在處理", "エージェントが作業中です", "에이전트가 작업 중입니다"},
	"web.taskCancel":     {"Cancel task", "取消任务", "取消任務", "作業を中止", "작업 취소"},
	"web.taskDone":       {"Task done", "任务完成", "任務完成", "作業完了", "작업 완료"},
	"web.taskFailed":     {"Task failed", "任务失败", "任務失敗", "作業失敗", "작업 실패"},
	"web.taskCancelled":  {"Task cancelled", "任务已取消", "任務已取消", "作業を中止しました", "작업 취소됨"},
	"web.autoIn":         {"Sends automatically in %s", "%s 后自动发送", "%s 後自動傳送", "%s 後に自動送信", "%s 후 자동 전송"},
	"web.autoStopped":    {"Matches an auto-send rule, but auto-send is not running", "符合自动发送规则，但自动发送未运行", "符合自動傳送規則，但自動傳送未執行", "自動送信ルールに一致しますが、自動送信は停止中です", "자동 전송 규칙에 맞지만 자동 전송이 실행 중이 아닙니다"},
	"web.autoHold":       {"Don’t send automatically", "不自动发送", "不自動傳送", "自動送信しない", "자동 전송 안 함"},
	"web.stuck":          {"Slack did not confirm this message", "Slack 没有确认这条消息是否发出", "Slack 沒有確認這則訊息是否送出", "Slack がこのメッセージの送信を確認していません", "Slack이 이 메시지의 전송을 확인하지 않았습니다"},
	"web.stuckHelp":      {"Check the conversation in Slack first.", "请先到 Slack 对话里看一眼。", "請先到 Slack 對話裡看一眼。", "まず Slack の会話を確認してください。", "먼저 Slack 대화를 확인하세요."},
	"web.stuckPosted":    {"It was posted", "已经发出", "已經送出", "送信されていた", "전송됨"},
	"web.stuckNotPosted": {"It was not posted", "没有发出", "沒有送出", "送信されていない", "전송되지 않음"},
	"web.superseded":     {"Replaced by a newer draft", "已被更新的草稿取代", "已被更新的草稿取代", "新しい下書きに置き換えられました", "새 초안으로 대체됨"},
	"web.sentToast":      {"Sent to %s", "已发送给 %s", "已傳送給 %s", "%s に送信しました", "%s에게 전송함"},
	"web.unsaved":        {"Save or discard your changes first.", "请先保存或放弃修改。", "請先儲存或放棄修改。", "先に変更を保存するか破棄してください。", "먼저 변경 사항을 저장하거나 취소하세요."},

	"web.delete":           {"Delete", "删除", "刪除", "削除", "삭제"},
	"web.deleteThread":     {"Delete all from this conversation", "删除这段对话的全部消息", "刪除這段對話的全部訊息", "この会話のメッセージをすべて削除", "이 대화의 메시지 모두 삭제"},
	"web.deleteDraftTitle": {"Delete this unsent draft?", "删除这条还没发送的草稿？", "刪除這則尚未傳送的草稿？", "未送信の下書きを削除しますか？", "보내지 않은 초안을 삭제할까요?"},
	"web.deleteDraftHelp":  {"The reply is lost. Skip keeps it under Skipped.", "回复内容会丢失。如果只是不想发，点「跳过」会保留在「已跳过」里。", "回覆內容會遺失。如果只是不想傳送，點「略過」會保留在「已略過」裡。", "返信は失われます。「スキップ」なら残ります。", "답장이 사라집니다. 건너뛰기를 누르면 남아 있습니다."},
	"web.set.data":         {"Delete all data", "清除所有数据", "清除所有資料", "すべてのデータを削除", "모든 데이터 삭제"},
	"web.set.dataHelp":     {"Every message and draft stored on this Mac. Slack and your settings are not affected.", "删除保存在这台电脑上的全部消息和草稿。Slack 里的内容和你的设置不受影响。", "刪除儲存在這台電腦上的全部訊息和草稿。Slack 裡的內容和你的設定不受影響。", "この Mac に保存されたすべてのメッセージと下書きを削除します。Slack と設定には影響しません。", "이 Mac에 저장된 모든 메시지와 초안을 삭제합니다. Slack과 설정에는 영향이 없습니다."},
	"web.set.dataButton":   {"Delete…", "清除…", "清除…", "削除…", "삭제…"},
	"web.set.dataTitle":    {"Delete all messages and drafts?", "清除全部消息和草稿？", "清除全部訊息和草稿？", "すべてのメッセージと下書きを削除しますか？", "모든 메시지와 초안을 삭제할까요?"},
	"web.set.dataPending":  {"This cannot be undone. Drafts still waiting for review: %s.", "清除后无法恢复，其中还有 %s 条草稿没有审核。", "清除後無法復原，其中還有 %s 則草稿未審核。", "元に戻せません。確認待ちの下書き: %s 件。", "되돌릴 수 없습니다. 검토 대기 중인 초안: %s개."},
	"web.set.dataFinal":    {"This cannot be undone.", "清除后无法恢复。", "清除後無法復原。", "元に戻せません。", "되돌릴 수 없습니다."},
	"web.set.dataDone":     {"Deleted", "已清除", "已清除", "削除しました", "삭제됨"},
	"web.set.dataKept":     {"Deleted. %s drafts stayed because they are being sent or are with the agent.", "已清除。有 %s 条草稿正在发送或由 Agent 处理，暂时保留。", "已清除。有 %s 則草稿正在傳送或由 Agent 處理，暫時保留。", "削除しました。送信中または作業中の下書き %s 件は残しました。", "삭제했습니다. 전송 중이거나 작업 중인 초안 %s개는 남겼습니다."},
	"web.filterUnread":     {"Unread", "未读", "未讀", "未読", "읽지 않음"},
	"web.filterAll":        {"All", "全部", "全部", "すべて", "전체"},
	"web.markAll":          {"Mark all as read", "全部标为已读", "全部標為已讀", "すべて既読にする", "모두 읽음으로 표시"},
	"web.markRead":         {"Mark as read", "标为已读", "標為已讀", "既読にする", "읽음으로 표시"},
	"web.markUnread":       {"Mark as unread", "标为未读", "標為未讀", "未読にする", "읽지 않음으로 표시"},
	"web.noUnread":         {"No unread messages", "没有未读消息", "沒有未讀訊息", "未読メッセージはありません", "읽지 않은 메시지가 없습니다"},
	"web.noMessagesHelp":   {"Direct messages and mentions the listener receives are kept here for 14 days.", "监听期间收到的私聊和 @你的消息会在这里保留 14 天。", "監聽期間收到的私訊和 @你的訊息會在這裡保留 14 天。", "受信した DM とメンションは 14 日間ここに残ります。", "수신한 DM과 멘션은 14일 동안 여기에 보관됩니다."},
	"web.alertsOff":        {"Message alerts are off", "消息弹窗提醒未开启", "訊息彈窗提醒未開啟", "メッセージ通知はオフです", "메시지 알림이 꺼져 있습니다"},
	"web.alertsSetUp":      {"Set up", "去设置", "去設定", "設定する", "설정하기"},
	"web.alertFailed":      {"Couldn’t show a desktop alert", "桌面弹窗没有显示出来", "桌面彈窗沒有顯示出來", "デスクトップ通知を表示できませんでした", "데스크톱 알림을 표시하지 못했습니다"},

	"web.set.alerts":          {"Message alerts", "消息弹窗提醒", "訊息彈窗提醒", "メッセージ通知", "메시지 알림"},
	"web.set.alertsHelp":      {"Alerts you on the desktop as soon as a message reaches you, even when the agent writes no draft.", "有人找你就立刻在桌面提醒，不管 Agent 有没有写草稿。", "有人找你就立刻在桌面提醒，不管 Agent 有沒有寫草稿。", "エージェントが下書きを作らない場合でも、メッセージが届くとすぐにデスクトップで知らせます。", "에이전트가 초안을 쓰지 않아도 메시지가 오면 바로 데스크톱에 알립니다."},
	"web.set.style":           {"Alert style", "提醒方式", "提醒方式", "通知の形式", "알림 방식"},
	"web.set.styleWindow":     {"Pop-up window", "弹窗", "彈窗", "ポップアップ", "팝업 창"},
	"web.set.styleWindowHelp": {"Stays on top of every window until you close it. Needs no permission.", "置顶显示，手动关闭才会消失，不需要系统权限。", "置頂顯示，手動關閉才會消失，不需要系統權限。", "閉じるまで最前面に表示されます。権限は不要です。", "닫을 때까지 맨 위에 표시됩니다. 권한이 필요 없습니다."},
	"web.set.styleBanner":     {"macOS notification", "macOS 通知", "macOS 通知", "macOS の通知", "macOS 알림"},
	"web.set.styleBannerHelp": {"Disappears after a few seconds. Needs notification permission.", "几秒后自动消失，需要通知权限。", "幾秒後自動消失，需要通知權限。", "数秒で消えます。通知の許可が必要です。", "몇 초 후 사라집니다. 알림 권한이 필요합니다."},
	"web.set.kinds":           {"Alert me about", "提醒范围", "提醒範圍", "通知する対象", "알림 대상"},
	"web.set.kindDM":          {"Direct messages", "私聊", "私訊", "ダイレクトメッセージ", "다이렉트 메시지"},
	"web.set.kindMention":     {"Mentions of me", "@我的消息", "@我的訊息", "自分へのメンション", "나에 대한 멘션"},
	"web.set.kindBroadcast":   {"@channel, @here and @everyone", "@channel、@here、@everyone", "@channel、@here、@everyone", "@channel、@here、@everyone", "@channel, @here, @everyone"},
	"web.set.people":          {"From", "发送人", "傳送者", "送信者", "보낸 사람"},
	"web.set.everyone":        {"Everyone", "所有人", "所有人", "全員", "모든 사람"},
	"web.set.addPerson":       {"Only from: type a name…", "只看指定的人：输入姓名…", "只看指定的人：輸入姓名…", "特定の人のみ: 名前を入力…", "특정 사람만: 이름 입력…"},
	"web.set.schedule":        {"Only during working hours", "只在工作时间提醒", "只在工作時間提醒", "勤務時間のみ通知", "근무 시간에만 알림"},
	"web.set.scheduleHelp":    {"Messages that arrive outside these hours alert you when the next period starts.", "其他时间收到的消息，会在下个工作时段开始时提醒。", "其他時間收到的訊息，會在下個工作時段開始時提醒。", "時間外に届いたメッセージは、次の時間帯の開始時に通知します。", "시간 외에 온 메시지는 다음 시간대가 시작될 때 알립니다."},
	"web.set.days":            {"Days", "星期", "星期", "曜日", "요일"},
	"web.set.hours":           {"Hours", "时间", "時間", "時間", "시간"},
	"web.set.hours.from":      {"Start time", "开始时间", "開始時間", "開始時刻", "시작 시간"},
	"web.set.hours.to":        {"End time", "结束时间", "結束時間", "終了時刻", "종료 시간"},
	"web.set.to":              {"to", "至", "至", "〜", "~"},
	"web.set.down":            {"Tell me when the listener stops", "监听中断时提醒我", "監聽中斷時提醒我", "受信が止まったら知らせる", "수신이 중단되면 알림"},
	"web.set.downHelp":        {"After 2 minutes without a connection, unless you stopped it yourself.", "断开超过 2 分钟时提醒，你自己停止的除外。", "中斷超過 2 分鐘時提醒，你自己停止的除外。", "接続が 2 分以上切れたとき（自分で停止した場合を除く）。", "2분 이상 연결이 끊기면 알립니다(직접 중지한 경우 제외)."},
	"web.set.test":            {"Test with one message", "测试一条", "測試一則", "1 件でテスト", "1개로 테스트"},
	"web.set.testMany":        {"Test with several", "测试多条", "測試多則", "複数件でテスト", "여러 개로 테스트"},
	"web.set.design":          {"Pop-up design", "弹窗样式", "彈窗樣式", "ポップアップのデザイン", "팝업 디자인"},
	"web.set.designHelp":      {"Pick one to see it on your screen.", "点一下就会弹出来给你看。", "點一下就會彈出來給你看。", "選ぶと画面に表示されます。", "선택하면 화면에 표시됩니다."},
	"web.design.call":         {"Caller", "来电卡", "來電卡", "着信風", "전화 스타일"},
	"web.design.system":       {"System", "系统风", "系統風", "システム風", "시스템 스타일"},
	"web.design.bar":          {"Top bar", "黑色长条", "黑色長條", "上部バー", "상단 바"},
	"web.design.slack":        {"Slack", "Slack 原味", "Slack 原味", "Slack 風", "Slack 스타일"},
	"web.design.solid":        {"Solid purple", "整块紫", "整塊紫", "紫一色", "보라색 블록"},
	"web.design.cards":        {"Cards", "独立卡片", "獨立卡片", "カード", "카드"},
	"web.set.permission":      {"macOS notification permission", "macOS 通知权限", "macOS 通知權限", "macOS の通知の許可", "macOS 알림 권한"},
	"web.perm.checking":       {"Checking", "检查中", "檢查中", "確認中", "확인 중"},
	"web.perm.none":           {"Not available. Install the Xcode Command Line Tools (xcode-select --install).", "不可用。请先安装 Xcode 命令行工具（xcode-select --install）。", "無法使用。請先安裝 Xcode 命令列工具（xcode-select --install）。", "利用できません。Xcode Command Line Tools をインストールしてください（xcode-select --install）。", "사용할 수 없습니다. Xcode Command Line Tools를 설치하세요(xcode-select --install)."},
	"web.perm.notDetermined":  {"Not requested yet", "还没有申请", "尚未申請", "未申請", "아직 요청하지 않음"},
	"web.perm.denied":         {"Turned off in System Settings", "已在系统设置中关闭", "已在系統設定中關閉", "システム設定でオフになっています", "시스템 설정에서 꺼져 있음"},
	"web.perm.authorized":     {"Allowed", "已允许", "已允許", "許可済み", "허용됨"},
	"web.perm.authorizedTemp": {"Allowed. Notifications disappear by themselves; choose the persistent style in System Settings to keep them.", "已允许。通知会自动消失，如需一直保留，请在系统设置中改为持续显示。", "已允許。通知會自動消失，如需一直保留，請在系統設定中改為持續顯示。", "許可済み。通知は自動的に消えます。残したい場合はシステム設定で持続的な形式を選んでください。", "허용됨. 알림은 자동으로 사라집니다. 유지하려면 시스템 설정에서 지속 스타일을 선택하세요."},
	"web.perm.request":        {"Request permission", "申请权限", "申請權限", "許可を求める", "권한 요청"},
	"web.perm.open":           {"Open System Settings", "打开系统设置", "開啟系統設定", "システム設定を開く", "시스템 설정 열기"},

	"web.set.reminders":     {"Draft reminders", "草稿提醒", "草稿提醒", "下書きのリマインダー", "초안 알림"},
	"web.set.remindersHelp": {"Notifies you about a new draft and repeats while it waits for review.", "有新草稿时通知你，没审核前会重复提醒。", "有新草稿時通知你，未審核前會重複提醒。", "新しい下書きを通知し、確認されるまで繰り返します。", "새 초안을 알리고 검토할 때까지 반복합니다."},
	"web.set.interval":      {"Repeat every", "重复间隔", "重複間隔", "繰り返し間隔", "반복 간격"},
	"web.set.auto":          {"Auto-send", "自动发送", "自動傳送", "自動送信", "자동 전송"},
	"web.set.autoHelp":      {"Drafts that match a rule below are sent without your review after the delay.", "符合下面规则的草稿，等待一段时间后会直接发出，不经你审核。", "符合下面規則的草稿，等待一段時間後會直接送出，不經你審核。", "下のルールに合う下書きは、待ち時間の後に確認なしで送信されます。", "아래 규칙에 맞는 초안은 대기 시간 후 검토 없이 전송됩니다."},
	"web.set.delay":         {"Wait before sending", "发送前等待", "傳送前等待", "送信までの待ち時間", "전송 전 대기"},
	"web.set.rules":         {"Rules", "规则", "規則", "ルール", "규칙"},
	"web.set.noRules":       {"No rules. Every draft waits for you.", "没有规则，每条草稿都等你审核。", "沒有規則，每則草稿都等你審核。", "ルールはありません。すべての下書きが確認待ちになります。", "규칙이 없습니다. 모든 초안이 검토를 기다립니다."},
	"web.set.rulePerson":    {"Person: type a name…", "添加人：输入姓名…", "新增人：輸入姓名…", "人: 名前を入力…", "사람: 이름 입력…"},
	"web.set.ruleChannel":   {"Channel: type a name…", "添加频道：输入名称…", "新增頻道：輸入名稱…", "チャンネル: 名前を入力…", "채널: 이름 입력…"},
	"web.set.ruleAll":       {"Add all drafts…", "添加所有草稿…", "新增所有草稿…", "すべての下書きを追加…", "모든 초안 추가…"},
	"web.set.ruleAllTitle":  {"Send every draft automatically?", "自动发送所有草稿？", "自動傳送所有草稿？", "すべての下書きを自動送信しますか？", "모든 초안을 자동으로 전송할까요?"},
	"web.set.ruleAllHelp":   {"Every reply the agent writes goes out under your name after the delay, waiting drafts included.", "Agent 写的每条回复都会在等待后以你的名义发出，包括现在待审核的草稿。", "Agent 寫的每則回覆都會在等待後以你的名義送出，包括現在待審核的草稿。", "エージェントが書いた返信は、確認待ちのものも含めて待ち時間の後に自分の名前で送信されます。", "에이전트가 쓴 모든 답장이 대기 중인 초안을 포함해 대기 시간 후 내 이름으로 전송됩니다."},
	"web.set.ruleAllDo":     {"Send all automatically", "全部自动发送", "全部自動傳送", "すべて自動送信", "모두 자동 전송"},
	"web.set.remove":        {"Remove", "移除", "移除", "削除", "제거"},
	"web.set.wake":          {"Wake words", "唤醒词", "喚醒詞", "ウェイクワード", "호출어"},
	"web.set.wakeHelp":      {"Post one in a Slack conversation and the agent drafts a reply for it.", "在 Slack 对话里发出唤醒词，Agent 就会为这段对话写一条草稿。", "在 Slack 對話裡送出喚醒詞，Agent 就會為這段對話寫一則草稿。", "Slack の会話に投稿すると、エージェントがその会話への返信を下書きします。", "Slack 대화에 입력하면 에이전트가 답장 초안을 씁니다."},
	"web.set.noWake":        {"None. Wake words are off.", "没有唤醒词，该功能已关闭。", "沒有喚醒詞，該功能已關閉。", "なし。ウェイクワードはオフです。", "없음. 호출어가 꺼져 있습니다."},
	"web.set.wakeAdd":       {"New wake word", "新的唤醒词", "新的喚醒詞", "新しいウェイクワード", "새 호출어"},
	"web.set.add":           {"Add", "添加", "新增", "追加", "추가"},
	"web.set.local":         {"Reply rules", "回复规则", "回覆規則", "返信ルール", "답장 규칙"},
	"web.set.localHelp":     {"How the agent writes for you: your name, language, signature and the repositories it checks. It reads them the next time it starts.", "告诉 Agent 怎么替你回复：称呼、语言、署名、要查的仓库等。下次启动时生效。", "告訴 Agent 怎麼替你回覆：稱呼、語言、署名、要查的儲存庫等。下次啟動時生效。", "名前、言語、署名、確認するリポジトリなど、エージェントの書き方を決めます。次回の起動時に反映されます。", "이름, 언어, 서명, 확인할 저장소 등 에이전트의 작성 방식을 정합니다. 다음 시작 시 적용됩니다."},
	"web.set.localNew":      {"You have no rules yet. This is the example; fill it in and save.", "你还没有设置规则。下面是示例，填好后保存即可。", "你還沒有設定規則。下面是範例，填好後儲存即可。", "まだルールがありません。以下は例です。記入して保存してください。", "아직 규칙이 없습니다. 아래 예시를 채워 저장하세요."},
	"web.set.localChanged":  {"The file changed while you were editing. Your text is kept below and is not saved yet.", "你编辑期间文件被改过。你的内容还在下面，尚未保存。", "你編輯期間檔案被改過。你的內容還在下面，尚未儲存。", "編集中にファイルが変更されました。入力した内容は下に残っていますが、まだ保存されていません。", "편집하는 동안 파일이 변경되었습니다. 작성한 내용은 아래에 남아 있지만 아직 저장되지 않았습니다."},
	"web.set.localReload":   {"Discard mine, load the file", "放弃我的，载入文件", "放棄我的，載入檔案", "自分の変更を破棄して読み込む", "내 변경을 버리고 파일 불러오기"},
	"web.set.localReplace":  {"Replace the file with mine", "用我的覆盖文件", "用我的覆蓋檔案", "自分の内容で上書きする", "내 내용으로 파일 덮어쓰기"},
	"web.set.general":       {"General", "通用", "一般", "一般", "일반"},
	"web.set.appearance":    {"Appearance", "外观", "外觀", "外観", "모양"},
	"web.set.lookHelp":      {"The alert window uses it too.", "桌面弹窗也会一起变。", "桌面彈窗也會一起變。", "通知ウインドウにも反映されます。", "알림 창에도 적용됩니다."},
	"web.appearance.auto":   {"System", "跟随系统", "跟隨系統", "システム", "시스템"},
	"web.appearance.light":  {"Light", "浅色", "淺色", "ライト", "라이트"},
	"web.appearance.dark":   {"Dark", "深色", "深色", "ダーク", "다크"},
	"web.set.accent":        {"Accent colour", "主题色", "主題色", "アクセントカラー", "강조 색상"},
	"web.accent.green":      {"Green", "绿色", "綠色", "グリーン", "초록"},
	"web.accent.blue":       {"Blue", "蓝色", "藍色", "ブルー", "파랑"},
	"web.accent.violet":     {"Violet", "紫色", "紫色", "バイオレット", "보라"},
	"web.accent.rose":       {"Rose", "玫红", "玫紅", "ローズ", "로즈"},
	"web.accent.graphite":   {"Graphite", "石墨", "石墨", "グラファイト", "그래파이트"},
	"web.set.language":      {"Language", "语言", "語言", "言語", "언어"},
	"web.set.languageHelp":  {"Also changes reminders and the terminal console.", "提醒和终端控制台也会一起切换。", "提醒和終端機控制台也會一起切換。", "リマインダーとターミナルのコンソールにも反映されます。", "알림과 터미널 콘솔에도 적용됩니다."},
	"web.set.domain":        {"Custom domain", "自定义域名", "自訂網域", "カスタムドメイン", "사용자 지정 도메인"},
	"web.set.domainHelp":    {"Open this page by name as well as by port. Names ending in .localhost work without any setup.", "除了端口，也能用域名打开本页。.localhost 结尾的域名不用额外配置。", "除了連接埠，也能用網域開啟本頁。.localhost 結尾的網域不用額外設定。", "ポート番号に加えて、名前でもこのページを開けます。.localhost で終わる名前は設定なしで使えます。", "포트뿐 아니라 이름으로도 이 페이지를 열 수 있습니다. .localhost로 끝나는 이름은 별도 설정 없이 쓸 수 있습니다."},
	"web.set.domainOpen":    {"Open", "打开", "開啟", "開く", "열기"},
	"web.set.domainWorks":   {"Available at %s", "可以用 %s 打开", "可以用 %s 開啟", "%s で開けます", "%s 주소로 열 수 있습니다"},
	"web.set.domainFix":     {"%s does not lead to this computer yet. Run this in a terminal, then check again:", "%s 还没有指向这台电脑。在终端运行下面的命令，再重新检查：", "%s 還沒有指向這台電腦。在終端機執行下面的命令，再重新檢查：", "%s はまだこのコンピューターを指していません。ターミナルで次を実行してから、もう一度確認してください:", "%s 이름이 아직 이 컴퓨터를 가리키지 않습니다. 터미널에서 다음을 실행한 뒤 다시 확인하세요:"},
	"web.set.domainTaken":   {"Another program answers at %s on this computer. Stop it, then check again.", "这台电脑上有其他程序占用了 %s，关掉后再重新检查。", "這台電腦上有其他程式佔用了 %s，關掉後再重新檢查。", "このコンピューターでは、ほかのプログラムが %s に応答しています。終了してから、もう一度確認してください。", "이 컴퓨터에서 다른 프로그램이 %s 주소에 응답하고 있습니다. 종료한 뒤 다시 확인하세요."},
	"web.set.domainCheck":   {"Check again", "重新检查", "重新檢查", "もう一度確認", "다시 확인"},
	"web.set.port80":        {"Leave out the port", "地址不带端口", "網址不帶連接埠", "ポート番号を省く", "주소에서 포트 생략"},
	"web.set.port80Help":    {"Uses port 80 on this computer. Turn it off when another program needs that port.", "会占用本机的 80 端口。其他程序要用 80 时请关掉。", "會佔用本機的 80 連接埠。其他程式要用 80 時請關掉。", "このコンピューターのポート 80 を使います。ほかのプログラムが使うときはオフにしてください。", "이 컴퓨터의 80번 포트를 사용합니다. 다른 프로그램이 이 포트를 써야 하면 끄세요."},
	"web.set.port80Busy":    {"Another program is using port 80, so the address keeps its port for now.", "80 端口正被其他程序占用，地址暂时要带端口。", "80 連接埠正被其他程式佔用，網址暫時要帶連接埠。", "ポート 80 はほかのプログラムが使用中のため、いまはポート番号が必要です。", "다른 프로그램이 80번 포트를 쓰고 있어 지금은 주소에 포트가 필요합니다."},
	"web.set.port80Denied":  {"This system does not let the autopilot use port 80, so the address keeps its port.", "系统不允许 autopilot 使用 80 端口，地址需要带端口。", "系統不允許 autopilot 使用 80 連接埠，網址需要帶連接埠。", "このシステムではポート 80 を使えないため、ポート番号が必要です。", "이 시스템에서는 80번 포트를 쓸 수 없어 주소에 포트가 필요합니다."},
	"web.set.autoOpen":      {"Open this page when the autopilot starts", "启动 autopilot 时打开本页", "啟動 autopilot 時開啟本頁", "autopilot の開始時にこのページを開く", "autopilot 시작 시 이 페이지 열기"},
	"web.set.autoOpenHelp":  {"A click on a draft reminder then opens this page too, instead of the terminal.", "开启后，点击草稿提醒也会打开本页，而不是终端。", "開啟後，點擊草稿提醒也會開啟本頁，而不是終端機。", "オンにすると、下書きのリマインダーをクリックしたときもターミナルではなくこのページが開きます。", "켜면 초안 알림을 클릭할 때도 터미널 대신 이 페이지가 열립니다."},
	"web.set.termTheme":     {"Terminal console theme", "终端控制台主题", "終端機控制台主題", "ターミナルのテーマ", "터미널 콘솔 테마"},
	"web.set.termGroup":     {"Terminal console grouping", "终端控制台分组", "終端機控制台分組", "ターミナルのグループ化", "터미널 콘솔 그룹"},
	"web.set.themeAuto":     {"Match the terminal", "跟随终端", "跟隨終端機", "ターミナルに合わせる", "터미널에 맞춤"},
	"web.saved":             {"Saved", "已保存", "已儲存", "保存しました", "저장됨"},
	"web.noMatch":           {"No match", "没有找到", "沒有找到", "見つかりません", "일치 항목 없음"},
	"web.loading":           {"Loading", "加载中", "載入中", "読み込み中", "불러오는 중"},
}

func init() {
	for key, texts := range webText {
		for i, l := range languages {
			l.catalog[key] = texts[i]
		}
	}
}

// webTexts is everything the page shows, in the current language, plus the choices of the language, theme and
// grouping menus.
func webTexts() map[string]any {
	text := map[string]string{}
	for key := range maps.Keys(languages[0].catalog) {
		for _, prefix := range []string{"web.", "box.", "theme.", "group.", "settings.listener"} {
			if strings.HasPrefix(key, prefix) {
				text[key] = T(key)
			}
		}
	}
	langs := make([][2]string, len(languages))
	for i, l := range languages {
		langs[i] = [2]string{l.code, l.name}
	}
	themeNames := make([]string, len(themes))
	for i, t := range themes {
		themeNames[i] = t.Name
	}
	return map[string]any{"language": currentLanguage().code, "text": text, "languages": langs, "themes": themeNames, "groups": groupModeNames,
		"appearances": webAppearances, "accents": webAccents, "designs": alertDesigns}
}
