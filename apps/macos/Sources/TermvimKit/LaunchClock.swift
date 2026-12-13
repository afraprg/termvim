import Darwin
import Foundation

/// Time since this process started, from the kernel's record of the start
/// time (so it includes dyld and runtime setup, not just `main`).
public enum LaunchClock {
    public static func millisecondsSinceLaunch() -> Double? {
        var info = kinfo_proc()
        var size = MemoryLayout<kinfo_proc>.stride
        var mib: [Int32] = [CTL_KERN, KERN_PROC, KERN_PROC_PID, getpid()]
        guard sysctl(&mib, 4, &info, &size, nil, 0) == 0 else { return nil }
        let start = info.kp_proc.p_un.__p_starttime
        var now = timeval()
        gettimeofday(&now, nil)
        let s = Double(now.tv_sec - start.tv_sec) * 1000
        let us = Double(Int(now.tv_usec) - Int(start.tv_usec)) / 1000
        return s + us
    }

    nonisolated(unsafe) private static var reported = false
    private static let tracing = ProcessInfo.processInfo.environment["TERMVIM_TRACE_LAUNCH"] == "1"

    /// With TERMVIM_TRACE_LAUNCH=1, logs a launch milestone to stderr.
    public static func mark(_ label: String) {
        guard tracing, !reported, let ms = millisecondsSinceLaunch() else { return }
        FileHandle.standardError.write(Data(String(format: "termvim: %6.0f ms  %@\n", ms, label).utf8))
    }

    /// Logs (once, to stderr) how long the first terminal frame took to
    /// appear. Contains no terminal content. Call on the main thread.
    public static func reportFirstFrame() {
        guard !reported, let ms = millisecondsSinceLaunch() else { return }
        reported = true
        FileHandle.standardError.write(Data(String(format: "termvim: first terminal frame %.0f ms after launch\n", ms).utf8))
    }
}
