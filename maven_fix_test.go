package headroom_test

import (
	"strings"
	"testing"

	"github.com/headroom-go/headroom/compress"
)

func TestMavenLogCompressionFixes(t *testing.T) {
	mavenFailure := strings.Join([]string{
		"[INFO] Scanning for projects...",
		"[INFO] ",
		"[INFO] -----------------< com.example:my-app >------------------",
		"[INFO] Building my-app 1.0-SNAPSHOT",
		"[INFO]   from pom.xml",
		"[INFO] --------------------------------[ jar ]---------------------------------",
		"[INFO] ",
		"[INFO] --- maven-clean-plugin:3.2.0:clean (default-clean) @ my-app ---",
		"[INFO] Deleting /path/to/target",
		"[INFO] ",
		"[INFO] --- maven-resources-plugin:3.3.0:resources (default-resources) @ my-app ---",
		"[INFO] Copying 1 resource from src/main/resources to target/classes",
		"[INFO] ",
		"[INFO] --- maven-compiler-plugin:3.11.0:compile (default-compile) @ my-app ---",
		"[INFO] Changes detected - recompiling the module! :source",
		"[INFO] Compiling 42 source files to /path/to/target/classes",
		"[WARNING] /path/to/src/main/java/com/example/App.java:[15,20] unchecked cast",
		"[WARNING] /path/to/src/main/java/com/example/Util.java:[42,10] deprecated API",
		"[INFO] ",
		"[INFO] --- maven-surefire-plugin:3.1.2:test (default-test) @ my-app ---",
		"[INFO] Using auto detected provider org.apache.maven.surefire.junitplatform.JUnitPlatformProvider",
		"[INFO] ",
		"[INFO] -------------------------------------------------------",
		"[INFO]  T E S T S",
		"[INFO] -------------------------------------------------------",
		"[INFO] Running com.example.FooTest",
		"[INFO] Tests run: 3, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.123 s -- in com.example.FooTest",
		"[INFO] Running com.example.BarTest",
		"[ERROR] Tests run: 2, Failures: 1, Errors: 0, Skipped: 0, Time elapsed: 0.456 s <<< FAILURE! -- in com.example.BarTest",
		"[ERROR] com.example.BarTest.testDivide  Time elapsed: 0.123 s  <<< FAILURE!",
		"java.lang.AssertionError: expected:<42> but was:<0>",
		"\tat com.example.BarTest.testDivide(BarTest.java:25)",
		"[INFO] ",
		"[INFO] Results:",
		"[ERROR]   Failures: ",
		"[ERROR]     BarTest.testDivide:25 expected:<42> but was:<0>",
		"[INFO] ",
		"[ERROR] Tests run: 5, Failures: 1, Errors: 0, Skipped: 0",
		"[INFO] ",
		"[INFO] ------------------------------------------------------------------------",
		"[INFO] BUILD FAILURE",
		"[INFO] ------------------------------------------------------------------------",
		"[INFO] Total time:  12.345 s",
		"[INFO] Finished at: 2024-06-08T15:30:00+08:00",
		"[INFO] ------------------------------------------------------------------------",
		"[ERROR] Failed to execute goal org.apache.maven.plugins:maven-surefire-plugin:3.1.2:test (default-test) on project my-app: There are test failures.",
		"[ERROR] ",
		"[ERROR] Please refer to /path/to/target/surefire-reports for the individual test results.",
		"[ERROR] ",
		"[ERROR] -> [Help 1]",
		"[ERROR] ",
		"[ERROR] To see the full stack trace of the errors, re-run Maven with the -e switch.",
		"[ERROR] Re-run Maven using the -X switch to enable full debug logging.",
		"[ERROR] ",
		"[ERROR] For more information about the errors and possible solutions, please read the following articles:",
		"[ERROR] [Help 1] http://cwiki.apache.org/confluence/display/MAVEN/MojoFailureException",
	}, "\n")

	mavenSuccess := strings.Join([]string{
		"[INFO] Scanning for projects...",
		"[INFO] ",
		"[INFO] -----------------< com.example:my-app >------------------",
		"[INFO] Building my-app 1.0-SNAPSHOT",
		"[INFO]   from pom.xml",
		"[INFO] --------------------------------[ jar ]---------------------------------",
		"[INFO] ",
		"[INFO] --- maven-compiler-plugin:3.11.0:compile (default-compile) @ my-app ---",
		"[INFO] Compiling 42 source files to /path/to/target/classes",
		"[WARNING] /path/to/App.java uses unchecked or unsafe operations.",
		"[WARNING] Recompile with -Xlint:unchecked for details.",
		"[INFO] ",
		"[INFO] --- maven-surefire-plugin:3.1.2:test (default-test) @ my-app ---",
		"[INFO] ",
		"[INFO] -------------------------------------------------------",
		"[INFO]  T E S T S",
		"[INFO] -------------------------------------------------------",
		"[INFO] Running com.example.FooTest",
		"[INFO] Tests run: 3, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.123 s -- in com.example.FooTest",
		"[INFO] Running com.example.BarTest",
		"[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.089 s -- in com.example.BarTest",
		"[INFO] ",
		"[INFO] Results:",
		"[INFO] ",
		"[INFO] Tests run: 5, Failures: 0, Errors: 0, Skipped: 0",
		"[INFO] ",
		"[INFO] ------------------------------------------------------------------------",
		"[INFO] BUILD SUCCESS",
		"[INFO] ------------------------------------------------------------------------",
		"[INFO] Total time:  5.678 s",
		"[INFO] Finished at: 2024-06-08T15:30:00+08:00",
		"[INFO] ------------------------------------------------------------------------",
	}, "\n")

	t.Run("Fix1_WarningsPreserved", func(t *testing.T) {
		// Issue 1: Warnings should be kept (not silently dropped).
		r := compress.CompressLog(mavenFailure, simpleCount)
		if !strings.Contains(r.Compressed, "unchecked cast") {
			t.Error("FIX FAILED: warning 'unchecked cast' still dropped")
		}
		if !strings.Contains(r.Compressed, "deprecated API") {
			t.Error("FIX FAILED: warning 'deprecated API' still dropped")
		}

		r2 := compress.CompressLog(mavenSuccess, simpleCount)
		if !strings.Contains(r2.Compressed, "unchecked or unsafe") {
			t.Error("FIX FAILED: warning 'unchecked or unsafe' still dropped in success build")
		}
	})

	t.Run("Fix2_StructureMarkersPreserved", func(t *testing.T) {
		// Issue 2: Maven plugin/goal markers should be kept.
		r := compress.CompressLog(mavenFailure, simpleCount)
		if !strings.Contains(r.Compressed, "maven-compiler-plugin") {
			t.Error("FIX FAILED: plugin structure marker 'maven-compiler-plugin' still dropped")
		}
		if !strings.Contains(r.Compressed, "maven-surefire-plugin") {
			t.Error("FIX FAILED: plugin structure marker 'maven-surefire-plugin' still dropped")
		}
		// Dash separators should be kept
		dashCount := strings.Count(r.Compressed, "-------")
		if dashCount < 2 {
			t.Errorf("FIX FAILED: expected at least 2 dash separator lines, got %d", dashCount)
		}
	})

	t.Run("Fix3_TimingMetadataPreserved", func(t *testing.T) {
		// Issue 3: Total time and Finished at should be kept.
		r := compress.CompressLog(mavenFailure, simpleCount)
		if !strings.Contains(r.Compressed, "Total time:") {
			t.Error("FIX FAILED: 'Total time:' still dropped in failure case")
		}
		if !strings.Contains(r.Compressed, "Finished at:") {
			t.Error("FIX FAILED: 'Finished at:' still dropped in failure case")
		}

		r2 := compress.CompressLog(mavenSuccess, simpleCount)
		if !strings.Contains(r2.Compressed, "Total time:") {
			t.Error("FIX FAILED: 'Total time:' still dropped in success case")
		}
	})

	t.Run("NoRegressions_ErrorsStillPreserved", func(t *testing.T) {
		r := compress.CompressLog(mavenFailure, simpleCount)
		if !strings.Contains(r.Compressed, "BUILD FAILURE") {
			t.Error("REGESSION: BUILD FAILURE lost")
		}
		if !strings.Contains(r.Compressed, "AssertionError") {
			t.Error("REGRESSION: AssertionError lost")
		}
		if !strings.Contains(r.Compressed, "BarTest.testDivide") {
			t.Error("REGRESSION: failing test details lost")
		}
	})

	t.Run("NoRegressions_BuildSuccessStillPreserved", func(t *testing.T) {
		r := compress.CompressLog(mavenSuccess, simpleCount)
		if !strings.Contains(r.Compressed, "BUILD SUCCESS") {
			t.Error("REGRESSION: BUILD SUCCESS lost")
		}
		if !strings.Contains(r.Compressed, "Tests run: 5, Failures: 0") {
			t.Error("REGRESSION: test summary lost")
		}
	})

	t.Run("CompressionStillEffective", func(t *testing.T) {
		r := compress.CompressLog(mavenFailure, simpleCount)
		ratio := float64(len(r.Compressed)) / float64(len(mavenFailure))
		t.Logf("Failure: %d -> %d bytes (%.0f%%)", len(mavenFailure), len(r.Compressed), ratio*100)
		// Small inputs (<60 lines) have high fixed cost from first5/last5.
		// Real Maven builds (100s of lines) compress far more aggressively.
		if ratio > 0.92 {
			t.Errorf("compression ratio too low: %.0f%% (want < 92%%)", ratio*100)
		}

		r2 := compress.CompressLog(mavenSuccess, simpleCount)
		ratio2 := float64(len(r2.Compressed)) / float64(len(mavenSuccess))
		t.Logf("Success: %d -> %d bytes (%.0f%%)", len(mavenSuccess), len(r2.Compressed), ratio2*100)
		if ratio2 > 0.92 {
			t.Errorf("compression ratio too low: %.0f%% (want < 92%%)", ratio2*100)
		}
	})
}
