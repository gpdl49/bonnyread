package metainfo

import "testing"

func TestFilesListsSingleAndMultiFileTorrents(t *testing.T) {
	single, err := Files([]byte(torrent("d" + fields + "e")))
	if err != nil || len(single) != 1 || single[0].Path != "x" || single[0].Length != 1 {
		t.Fatalf("single = %+v, %v", single, err)
	}
	const suffix = "4:name4:Show12:piece lengthi1e6:pieces40:0123456789012345678901234567890123456789e"
	multi, err := Files([]byte(torrent("d5:filesld6:lengthi1e4:pathl1:a5:e.mkveed6:lengthi1e4:pathl9:setup.exeeee" + suffix)))
	if err != nil || len(multi) != 2 || multi[0].Path != "Show/a/e.mkv" || multi[1].Path != "Show/setup.exe" || multi[1].Index != 1 {
		t.Fatalf("multi = %+v, %v", multi, err)
	}
	if _, err := Files([]byte("garbage")); err == nil {
		t.Fatal("garbage accepted")
	}
}
