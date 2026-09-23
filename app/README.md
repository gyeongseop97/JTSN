# JTSN v5.81 본체

Windows x64 Go 애플리케이션입니다. 상세 기능과 변환 지원 형식은 루트 README를 참고하세요.

## 테스트와 빌드

Go 1.23.12 기준으로 검증합니다.

```powershell
go test ./...
go vet ./...
go build -buildvcs=false -trimpath -ldflags="-s -w -H windowsgui" -o build/JTSN.exe .
```

배포용 설치 파일은 루트 `scripts/build-release.ps1`로 만듭니다. 문서 변환용 PowerShell 파일은 본체에 내장되므로 별도 배포가 필요하지 않습니다.

## Office 통합 검증

`office_conversion_integration_test.go`는 기본적으로 건너뜁니다. Office가 설치된 시험 PC에서 Word·PPT·Excel로 만든 가상 시험 문서만 사용하세요. `JTSN_OFFICE_TEST_DIR`로 지정한 폴더에 `word_sample.docx`, `ppt_sample.pptx`, `excel_sample.xlsx`를 두면 PDF 생성과 입력 보존을 검증합니다. 결과는 그 폴더의 `results/`에 보존됩니다.

현재 회귀 테스트는 파일명 충돌·복구, 중복의 바이트 대조와 삭제 직전 검증, 폴더 묶기, 동시 클립보드 저장, PDF 요청 상태, OCR 설정·정리, 퀵런처 위치 및 변환 출력 보존을 포함합니다. 일반 테스트는 실제 휴지통·프린터·사용자 문서를 조작하지 않습니다.
