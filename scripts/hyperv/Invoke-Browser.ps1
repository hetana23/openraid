# Open a page of the test VM in a real browser (headless Chrome with its own
# profile), run some JavaScript in it and save a screenshot.
#   Invoke-Browser.ps1 -Url https://... -Steps 'js1','js2' -Out shot.png
# Each step may be an async expression; its value is printed.
param([string]$Url, [string[]]$Steps = @(), [string]$Out, [int]$Wait = 4, [int]$Width = 1280, [int]$Height = 900)
$ErrorActionPreference = 'Stop'
$chrome = 'C:\Program Files\Google\Chrome\Application\chrome.exe'
$p = Start-Process $chrome -PassThru -ArgumentList '--headless=new', '--disable-gpu', '--ignore-certificate-errors', '--lang=ko-KR', '--remote-debugging-port=29444', '--user-data-dir=C:\freeraid-dev\chrome-test', "--window-size=$Width,$Height", 'about:blank'
try {
	for ($i = 0; $i -lt 50; $i++) { try { $t = (Invoke-RestMethod http://127.0.0.1:29444/json) | Where-Object type -eq page | Select-Object -First 1; if ($t) { break } } catch {}; Start-Sleep -Milliseconds 200 }
	$ws = New-Object Net.WebSockets.ClientWebSocket
	$none = [Threading.CancellationToken]::None
	$ws.ConnectAsync([Uri]$t.webSocketDebuggerUrl, $none).Wait()
	$script:id = 0
	function Send($method, $params) {
		$script:id++
		$b = [Text.Encoding]::UTF8.GetBytes((@{ id = $script:id; method = $method; params = $params } | ConvertTo-Json -Depth 6 -Compress))
		$ws.SendAsync([ArraySegment[byte]]::new($b), 'Text', $true, $none).Wait()
		$buf = New-Object byte[] 65536
		while ($true) {
			$ms = New-Object IO.MemoryStream
			do { $r = $ws.ReceiveAsync([ArraySegment[byte]]::new($buf), $none).Result; $ms.Write($buf, 0, $r.Count) } until ($r.EndOfMessage)
			$s = [Text.Encoding]::UTF8.GetString($ms.ToArray())
			if ($s.StartsWith("{`"id`":$($script:id),")) { return $s | ConvertFrom-Json }
		}
	}
	Send 'Page.navigate' @{ url = $Url } | Out-Null
	Start-Sleep $Wait
	foreach ($js in $Steps) {
		$r = Send 'Runtime.evaluate' @{ expression = $js; awaitPromise = $true; returnByValue = $true }
		if ($r.result.exceptionDetails) { 'JS error: ' + $r.result.exceptionDetails.exception.description } elseif ($null -ne $r.result.result.value) { [string]$r.result.result.value }
		Start-Sleep $Wait
	}
	if ($Out) { [IO.File]::WriteAllBytes($Out, [Convert]::FromBase64String((Send 'Page.captureScreenshot' @{ format = 'png' }).result.data)) }
} finally { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
