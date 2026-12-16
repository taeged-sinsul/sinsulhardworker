param(
    [string]$Executable = "$PSScriptRoot\..\dist\sinsulhardworker.exe",
    [ValidateSet('All','Done','10m','30m','Open')][string]$Action = 'All'
)
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public static class Spike {
    [StructLayout(LayoutKind.Sequential)]
    public struct Rect { public int Left, Top, Right, Bottom; }
    [StructLayout(LayoutKind.Sequential)]
    public struct IconId { public int Size; public IntPtr Window; public uint ID; public Guid Guid; }
    [DllImport("user32.dll")] public static extern IntPtr SetThreadDpiAwarenessContext(IntPtr context);
    [DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern IntPtr FindWindow(string cls, string title);
    [DllImport("user32.dll",CharSet=CharSet.Unicode)] public static extern IntPtr FindWindowEx(IntPtr parent,IntPtr last,string cls,string title);
    [DllImport("user32.dll")] public static extern IntPtr SendMessage(IntPtr h,int msg,int wp,int lp);
    public static IntPtr Done(IntPtr h) { return FindWindowEx(h,IntPtr.Zero,"Button","\uC644\uB8CC"); }
    public static int Count(IntPtr h) {
        IntPtr list=FindWindowEx(h,IntPtr.Zero,"SysListView32",null);
        return list==IntPtr.Zero ? -1 : SendMessage(list,0x1004,0,0).ToInt32();
    }
    [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();
    [DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
    [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
    [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr h);
    [DllImport("user32.dll")] public static extern bool IsZoomed(IntPtr h);
    [DllImport("user32.dll")] public static extern IntPtr GetWindow(IntPtr h, uint command);
    [DllImport("user32.dll")] public static extern uint GetWindowLong(IntPtr h, int index);
    [DllImport("user32.dll")] public static extern uint GetDpiForWindow(IntPtr h);
    [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out Rect r);
    [DllImport("user32.dll")] public static extern bool SystemParametersInfo(uint action, uint value, out Rect r, uint flags);
    [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr h, int msg, int wp, int lp);
    [DllImport("shell32.dll")] static extern int Shell_NotifyIconGetRect(ref IconId id,out Rect r);
    [DllImport("psapi.dll",SetLastError=true)] static extern bool QueryWorkingSet(IntPtr process,[Out] UIntPtr[] data,int bytes);
    public static long PrivateWorkingSet(IntPtr handle) {
        var data=new UIntPtr[262144];
        if (!QueryWorkingSet(handle,data,data.Length*IntPtr.Size)) throw new System.ComponentModel.Win32Exception();
        long pages=0;
        for (ulong n=1;n<=data[0].ToUInt64();n++) {
            // PSAPI_WORKING_SET_BLOCK.Shared is bit 8.
            if ((data[n].ToUInt64() & 0x100)==0) pages++;
        }
        return pages*Environment.SystemPageSize;
    }
    public static bool Tray(IntPtr h) {
        IconId i = new IconId { Size=Marshal.SizeOf(typeof(IconId)), Window=h, ID=1 };
        Rect r;
        return Shell_NotifyIconGetRect(ref i,out r)>=0;
    }
}
"@
function Assert-Spike($ok, $reason) { if (!$ok) { throw $reason } }
function Wait-Spike($condition, $reason) {
    $deadline = [DateTime]::UtcNow.AddSeconds(15)
    while (!(& $condition)) {
        [System.Windows.Forms.Application]::DoEvents()
        if ($app.HasExited -or [DateTime]::UtcNow -gt $deadline) { throw $reason }
        Start-Sleep -Milliseconds 25
    }
}
function Get-StartupValue {
    (Get-Item 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run').GetValue('SinsulHardWorker')
}
Write-Output "Executable $((Get-Item -LiteralPath $Executable).Length) bytes"
function Invoke-AlarmSmoke([string]$Action, $focusWindow) {
$startup = Get-StartupValue
$cls = 'SinsulHardWorkerTest'
Assert-Spike ([Spike]::FindWindow($cls,'SinsulHardWorker') -eq [IntPtr]::Zero) 'Test instance already running'
# Establish focus before launch. Never re-activate the fixture during measurement.
$focusWindow.Activate()
[void][Spike]::SetForegroundWindow($focusWindow.Handle)
[System.Windows.Forms.Application]::DoEvents()
Start-Sleep -Milliseconds 250
$before = [Spike]::GetForegroundWindow()
Assert-Spike ($before -ne [IntPtr]::Zero) 'No foreground window'
if ($before -ne $focusWindow.Handle) {
    # Windows may prevent activation. Identify and pin the existing foreground instead.
    [uint32]$owner = 0
    [void][Spike]::GetWindowThreadProcessId($before, [ref]$owner)
    $name = (Get-Process -Id $owner).ProcessName
    Assert-Spike ($name -ne 'sinsulhardworker') 'App cannot be the foreground fixture'
    Write-Warning "Windows denied fixture activation. Checking unchanged foreground against $name ($before)."
}
for ($n = 0; $n -lt 10; $n++) {
    [System.Windows.Forms.Application]::DoEvents()
    Start-Sleep -Milliseconds 50
    Assert-Spike ([Spike]::GetForegroundWindow() -eq $before) 'Cannot establish stable foreground for smoke test'
}
$oldDpi = [Spike]::SetThreadDpiAwarenessContext([IntPtr](-4))
$start = New-Object System.Diagnostics.ProcessStartInfo
$start.FileName = (Resolve-Path $Executable).Path
$start.Arguments = "--smoke-test --test-alarm --tray"
$start.UseShellExecute = $false
$start.CreateNoWindow = $true
# A loopback proxy traps any attempted external HTTP(S) request by the app.
$trapProxy = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
$trapProxy.Start()
$proxyUrl = "http://127.0.0.1:$($trapProxy.LocalEndpoint.Port)"
$start.EnvironmentVariables['HTTP_PROXY'] = $proxyUrl
$start.EnvironmentVariables['HTTPS_PROXY'] = $proxyUrl
$start.EnvironmentVariables['NO_PROXY'] = ''
$app = [System.Diagnostics.Process]::Start($start)
$main = [IntPtr]::Zero
try {
    Wait-Spike { [Spike]::FindWindow($cls+'Alarm','SinsulHardWorker') -ne [IntPtr]::Zero } 'Missing popup window'
    $main = [Spike]::FindWindow($cls,'SinsulHardWorker')
    $alarm = [Spike]::FindWindow($cls+'Alarm','SinsulHardWorker')
    Assert-Spike (![Spike]::IsWindowVisible($main) -and ![Spike]::IsWindowVisible($alarm)) 'Expected hidden windows'
    Assert-Spike ([Spike]::Tray($main)) 'Missing tray icon'
    $style = [Spike]::GetWindowLong($main,-16)
    Assert-Spike (($style -band 0x50000) -eq 0x10000) 'Expected maximize without thick frame'
    $rect = New-Object Spike+Rect
    $area = New-Object Spike+Rect
    [void][Spike]::GetWindowRect($main,[ref]$rect)
    [void][Spike]::SystemParametersInfo(48,0,[ref]$area,0)
    $scale = [Spike]::GetDpiForWindow($main)/96
    $width = $rect.Right-$rect.Left
    $height = $rect.Bottom-$rect.Top
    Assert-Spike ($width -eq [Math]::Min([int](1180*$scale),$area.Right-$area.Left) -and $height -eq [Math]::Min([int](740*$scale),$area.Bottom-$area.Top)) "Size $width x $height"
    Start-Sleep -Seconds 3
    $private = [Spike]::PrivateWorkingSet($app.Handle)
    Assert-Spike ($private -gt 0 -and ![Spike]::IsWindowVisible($alarm)) 'Idle sample unavailable'
    Write-Output "Tray present, hidden, main ${width}x${height}, scale $scale, private working set $private bytes"
    Wait-Spike {
        Assert-Spike ([Spike]::GetForegroundWindow() -eq $before) 'Foreground changed before alarm'
        [Spike]::IsWindowVisible($alarm)
    } 'Alarm did not appear'
    $after = [Spike]::GetForegroundWindow()
    $ex = [Spike]::GetWindowLong($alarm,-20)
    $style = [Spike]::GetWindowLong($alarm,-16)
    Assert-Spike ([Spike]::SendMessage($alarm,0x21,0,0).ToInt32() -eq 3) 'Expected MA_NOACTIVATE'
    Write-Output ('Popup style 0x{0:X8}, ex 0x{1:X8}, foreground {2} -> {3}' -f $style,$ex,$before,$after)
    Assert-Spike (($ex -band 0x08000088) -eq 0x08000088 -and ($style -band 2147483648) -eq 2147483648) 'Incorrect popup styles'
    Assert-Spike ([Spike]::GetWindow($alarm,4) -eq [IntPtr]::Zero) 'Popup has owner'
    [void][Spike]::GetWindowRect($alarm,[ref]$rect)
    Assert-Spike (($area.Right-$rect.Right) -eq [int](16*$scale) -and ($area.Bottom-$rect.Bottom) -eq [int](16*$scale)) 'Popup placement'
    Start-Sleep -Milliseconds 1500
    $later = [Spike]::GetForegroundWindow()
    Write-Output "Main $main popup $alarm later $later"
    Assert-Spike ($before -eq $after -and $before -eq $later) 'Foreground changed during alarm'
    Assert-Spike ([Spike]::IsWindowVisible($alarm) -and ![Spike]::IsWindowVisible($main) -and [Spike]::Tray($main)) 'Expected persistent popup with hidden main'
    $button = @('Done','10m','30m','Open').IndexOf($Action)
    # Popup buttons: 79 DIP wide on an 87 DIP pitch from x=21, y=104..136.
    $click = ([int](120*$scale) -shl 16) + [int]((60+87*$button)*$scale)
    [void][Spike]::PostMessage($alarm,0x202,0,$click)
    Wait-Spike { ![Spike]::IsWindowVisible($alarm) } "$Action did not acknowledge"
    if ($Action -ne 'Open') {
        Assert-Spike ([Spike]::GetForegroundWindow() -eq $before -and ![Spike]::IsWindowVisible($main)) "$Action stole focus or showed main"
        [void][Spike]::PostMessage($main,0x8001,0,0x202)
    }
    Wait-Spike { [Spike]::IsWindowVisible($main) } 'Tray restore failed'
    if ($Action -eq 'Open') {
        Wait-Spike { [Spike]::Count($main) -eq 1 -and [Spike]::Done($main) -ne [IntPtr]::Zero } 'Open did not select pending item'
        [void][Spike]::PostMessage([Spike]::Done($main),0xF5,0,0)
    }
    $expected = [int]($Action -in '10m','30m')
    Wait-Spike { [Spike]::Count($main) -eq $expected } 'Pending list has incorrect row count'
    [void][Spike]::PostMessage($main,0x112,0xf030,0)
    Wait-Spike { [Spike]::IsZoomed($main) } 'Maximize failed'
    [void][Spike]::PostMessage($main,0x10,0,0)
    Wait-Spike { ![Spike]::IsWindowVisible($main) } 'Close did not hide'
    Assert-Spike ([Spike]::Tray($main) -and !$app.HasExited) 'Tray lost on close'
    Start-Sleep -Milliseconds 1200
    Assert-Spike (![Spike]::IsWindowVisible($alarm)) 'Alarm reappeared after acknowledgement'
    Write-Output "PASS persistent bottom-right popup, unchanged focus, $Action, restore, maximize, close to tray"
} finally {
    if ($main -ne [IntPtr]::Zero) { [void][Spike]::PostMessage($main,0x111,2,0) }
    if (!$app.WaitForExit(3000)) { $app.Kill(); $app.WaitForExit() }
    $requestedNetwork = $trapProxy.Pending()
    $trapProxy.Stop()
    [void][Spike]::SetThreadDpiAwarenessContext($oldDpi)
}
Assert-Spike ($app.ExitCode -eq 0 -and $startup -eq (Get-StartupValue)) 'Exit or startup check failed'
Assert-Spike (!$requestedNetwork) 'Unexpected external HTTP request during smoke test'
Write-Output 'PASS clean exit, startup unchanged, zero external HTTP(S) requests'
}
$focusWindow = New-Object System.Windows.Forms.Form
try {
    $focusWindow.Text = 'SinsulHardWorker focus test'
    $focusWindow.Height = 90
    $focusWindow.Show()
    if ($Action -eq 'All') {
        foreach ($mode in 'Done','10m','30m','Open') { Invoke-AlarmSmoke $mode $focusWindow }
    } else { Invoke-AlarmSmoke $Action $focusWindow }
} finally {
    $focusWindow.Dispose()
}
