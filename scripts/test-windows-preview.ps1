param([Parameter(Mandatory=$true)][string]$Archive)
$ErrorActionPreference='Stop'
$ProgressPreference='SilentlyContinue'
$zip=Get-Item -LiteralPath $Archive
$digest=(Get-FileHash -LiteralPath $zip.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
if ((Get-Content -Raw -LiteralPath ($zip.FullName + '.sha256')).TrimEnd() -cne ($digest + '  ' + $zip.Name)) {
  throw 'ZIP checksum mismatch'
}
$oldTemp=$env:TEMP; $oldTmp=$env:TMP
$dir=Join-Path $oldTemp ('XDial preview smoke ' + [guid]::NewGuid().ToString('N'))
Add-Type -TypeDefinition @'
using System;
using System.Text;
using System.Diagnostics;
using System.Runtime.InteropServices;
public static class XDialTestWindow {
  public delegate bool WindowCallback(IntPtr h, IntPtr data);
  [DllImport("user32.dll")] static extern bool EnumThreadWindows(uint id, WindowCallback cb, IntPtr data);
  [DllImport("user32.dll",CharSet=CharSet.Unicode)] static extern int GetClassName(IntPtr h,StringBuilder s,int n);
  [DllImport("user32.dll",CharSet=CharSet.Unicode)] static extern int GetWindowText(IntPtr h,StringBuilder s,int n);
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h,out uint pid);
  [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr h,uint m,IntPtr w,IntPtr l);
  public static IntPtr Find(Process child) {
    IntPtr match=IntPtr.Zero;
    foreach(ProcessThread t in child.Threads) {
      EnumThreadWindows((uint)t.Id,delegate(IntPtr h,IntPtr x) {
        uint pid;GetWindowThreadProcessId(h,out pid);if(pid!=child.Id)return true;
        var cl=new StringBuilder(128);var title=new StringBuilder(128);GetClassName(h,cl,128);GetWindowText(h,title,128);
        if(cl.ToString()=="XDialDesktop" && title.ToString()=="XDial"){match=h;return false;}return true;
      },IntPtr.Zero);if(match!=IntPtr.Zero)break;
    }
    return match;
  }
}
'@


$win=[IntPtr]::Zero
$hadService = [bool](Get-Service -Name 'XDialService' -ErrorAction SilentlyContinue)
$proc=$null; $childUI=$null; $serviceChild=$null
try {
  $env:TEMP=(New-Item -ItemType Directory -Path (Join-Path $dir 'runtime') -Force).FullName
  $env:TMP=$env:TEMP
  Expand-Archive -LiteralPath $zip.FullName -DestinationPath $dir
  foreach ($name in @('XDial-Preview.exe','app/xdial-desktop.exe','app/xdial-service.exe')) {
    if ((Get-AuthenticodeSignature -LiteralPath (Join-Path $dir $name)).Status -ne 'NotSigned') {
      throw "Unexpected signing status for $name"
    }
  }
  $psi=New-Object System.Diagnostics.ProcessStartInfo
  $psi.FileName=Join-Path $dir 'XDial-Preview.exe'; $psi.Arguments='--diagnostics'; $psi.WorkingDirectory=$dir
  $psi.UseShellExecute=$false; $psi.RedirectStandardInput=$false; $psi.RedirectStandardOutput=$true; $psi.RedirectStandardError=$true
  $proc=New-Object System.Diagnostics.Process; $proc.StartInfo=$psi
  if(!$proc.Start()){throw 'Could not start launcher'}
  $until=(Get-Date).AddSeconds(28)
  do{
    Start-Sleep -Milliseconds 300
    if($proc.HasExited){throw ('Launcher exited: '+$proc.ExitCode+' '+$proc.StandardError.ReadToEnd())}
    $lines=Get-CimInstance -ClassName Win32_Process -Filter ("ParentProcessId = "+$proc.Id)
    $d=$lines | Where-Object Name -eq 'xdial-desktop.exe' | Select-Object -First 1
    $s=$lines | Where-Object Name -eq 'xdial-service.exe' | Select-Object -First 1
    if($d -and $s){
      $childUI=Get-Process -Id $d.ProcessId -ErrorAction Stop
      $serviceChild=Get-Process -Id $s.ProcessId -ErrorAction Stop
      $win=[XDialTestWindow]::Find($childUI); if($win -ne [IntPtr]::Zero){break}
    }
  }while((Get-Date) -lt $until)
  if(!$childUI -or $win -eq [IntPtr]::Zero){'Child UI alive: '+[bool]$childUI+'; local service alive: '+[bool]$serviceChild; throw 'XDialDesktop window not observed from remote test session'}
  if(-not [XDialTestWindow]::PostMessage($win,0x10,[IntPtr]::Zero,[IntPtr]::Zero)) {throw 'Could not request close on test UI'}
  if(-not $proc.WaitForExit(10000)) {throw 'Preview failed to exit with its window'}
  $output=$proc.StandardOutput.ReadToEnd().Trim()
  if (-not $output.StartsWith('PREVIEW_READY ')){throw 'Missing authenticated service status'}
  $fact=$output.Substring(14)|ConvertFrom-Json
  if ($fact.code -ne 'ok' -or (@('wintun-absent','wfp-absent') -notcontains $fact.status.ingressScope) -or $fact.status.connection.phase -ne 'disconnected'){throw ('Unexpected status '+$output)}
  if($proc.ExitCode -ne 0) {throw ('Preview exit '+$proc.ExitCode)}
  if(@(Get-ChildItem -LiteralPath $env:TEMP -Directory -Filter 'xdial-preview-*').Count -ne 0) {throw 'Preview state directory left behind'}
  if(!$serviceChild.HasExited -or !$childUI.HasExited) {throw 'Preview child left behind'}
  if([bool](Get-Service -Name 'XDialService' -ErrorAction SilentlyContinue) -ne $hadService) { throw 'SCM state changed' }
  'PASS ZIP checksum and unsigned preview executables'
  'PASS real XDial window + authenticated status: disconnected / ingress not installed'
  'PASS normal window close; app, launcher, and per-user service exited; SCM registration unchanged'
} finally {
  if($proc -and !$proc.HasExited){$proc.Kill();$proc.WaitForExit()}
  $env:TEMP=$oldTemp; $env:TMP=$oldTmp
  if(Test-Path -LiteralPath $dir){Remove-Item -Recurse -Force -LiteralPath $dir}
}
