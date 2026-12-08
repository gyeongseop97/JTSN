# JTSN · 잡툴사니

Windows 업무용 도구 모음입니다. 현재 소스 버전은 **v5.82**입니다.

## 설치와 업데이트

[최신 릴리스](https://github.com/gyeongseop97/JTSN/releases/latest)의 `JTSN_Setup_v*.exe`를 실행합니다. 설치된 프로그램의 설정에서 업데이트를 확인할 수 있습니다. 업데이트는 이 저장소의 GitHub Releases에서만 내려받으며 SHA-256을 검증합니다.

## v5.82 화면 개선

- 기본형·미니형·컴팩트형과 각 도구의 공통 색상, 버튼, 카드, 입력 영역을 정리했습니다.
- Noto Sans KR Regular/Medium/SemiBold를 내장합니다. PC에 폰트를 설치하지 않아도 동일한 글꼴을 사용합니다.
- 기능별 생성형 투명 PNG 아이콘 11개를 포함하고 화면 배율에 맞춰 고품질로 그립니다.
- 도형은 GDI+ 안티앨리어싱, 글자는 TrueType/ClearType, 각 프레임은 화면의 실제 해상도로 렌더링합니다.
- 화면 배율이나 모니터가 바뀌면 글꼴·도형·입력 위치를 다시 맞춥니다. 작업 영역보다 큰 창은 스크롤로 접근할 수 있도록 처리합니다.
- 원형 퀵런처는 투명도 기반 가장자리를 사용하며 PDF·OCR·클립보드 미리보기의 표시 품질을 개선했습니다.
- 설치·업데이트 창도 같은 글꼴과 버튼 규칙을 사용합니다. Windows가 제공하는 파일 선택창 등은 시스템 표시 설정을 따릅니다.

구조·간격 참고: [Fluent 2 Layout](https://fluent2.microsoft.design/layout), [Typography](https://fluent2.microsoft.design/typography), [Shapes](https://fluent2.microsoft.design/shapes/). Mobbin 검색은 연결 요금제 제한으로 참고 화면을 열지 못했습니다.

## 파일 형식 변환

기존 ‘이미지 변환’이 ‘파일 형식 변환’으로 통합되었습니다.

| 입력 | 출력 | 필요 프로그램 |
|---|---|---|
| Word: DOC, DOCX, DOCM, RTF | PDF | Microsoft Word |
| PowerPoint: PPT, PPTX, PPTM, PPS, PPSX | PDF | Microsoft PowerPoint |
| Excel: XLS, XLSX, XLSM | PDF | Microsoft Excel |
| 이미지: PNG, JPG, JPEG, GIF | PDF, PNG, JPG | 추가 설치 없음 |

1. 파일을 추가하거나 창으로 끌어다 놓습니다.
2. 출력 형식과 출력 폴더를 선택합니다. 폴더를 지정하지 않으면 각 원본 파일 옆에 저장합니다.
3. 변환 실행 후 파일별 저장 경로와 오류를 확인합니다.

원본 파일은 수정하지 않습니다. 결과 이름이 겹치면 `_converted_01` 등의 새 이름을 사용합니다. 이미지 크기를 조절할 수 있으며 GIF는 첫 프레임을 변환합니다. PDF를 편집 가능한 Word/PPT로 되돌리는 기능은 포함하지 않습니다.

문서 변환은 설치된 Office 앱을 이용합니다. 회사 문서 보안 프로그램이 내보낸 PDF를 보호할 경우 보호 상태를 유지합니다. 확인된 ShadowCube 보호 PDF는 결과에 안내하며 해당 보안 환경에서 열어야 합니다. 보안 설정이나 문서 보호를 해제하지 않습니다.

## 파일 보호와 기타 기능

- 중복 검사: 하위 폴더 수집 → 크기 비교 → 전체 SHA-256 → 바이트 단위 대조. 읽기 실패와 제외 항목도 안내합니다.
- 중복 삭제: 삭제 직전 내용·유지 파일을 재확인하고 유지 파일을 잠급니다. 네트워크·이동식 드라이브의 삭제는 차단합니다. Windows의 영구 삭제 경고를 유지합니다.
- ‘유지 권장’은 경로순 첫 파일입니다. 업무상 원본·보존 필요성을 자동 판별하지 않습니다. 검사·삭제 중 외부 프로그램의 파일 변경을 피하는 것이 좋습니다.
- 파일명 변경과 폴더 묶기: 충돌을 사전 확인하고 실패 시 복구하며 명시하지 않은 덮어쓰기를 차단합니다.
- PDF 도구, 인쇄, OCR, 고급 클립보드, 색상 추출, 텍스트 정리, 폴더 생성, 퀵런처를 제공합니다.

## 개발과 배포

- Windows x64, Go **1.23.12** 기준 검증.
- 일반 회귀 테스트는 Office나 사용자 파일 없이 임시 파일로 수행합니다.
- 실제 Office 변환 테스트는 시험 문서 폴더를 명시한 경우에만 실행합니다.

```powershell
cd app
go test ./...
go vet ./...
cd ..
./scripts/build-release.ps1 -Version 5.82
```

배포 스크립트는 본체와 설치 프로그램의 버전을 확인하고 테스트·정적 검사·빌드·패키징을 수행합니다. 기존 저장소의 복구용 본체 EXE를 변경하지 않고 임시 작업 폴더에서 새 본체 하나만 내장합니다. 소스 ZIP을 다시 풀어 빌드한 설치 파일의 SHA-256까지 비교합니다.

생성물은 `outputs/`에 저장됩니다.

- `JTSN_Setup_v5.82.exe`
- `JTSN_Setup_v5.82.exe.sha256.txt`
- `JTSN_v5.82_FULL_SOURCE.zip`
- `JTSN_v5.82_SHA256SUMS.txt`

`.github/workflows/release.yml`은 수동 실행으로 동일 검증을 수행하고 선택적으로 초안 릴리스를 만듭니다. 상세 원칙은 [RELEASE_POLICY.md](RELEASE_POLICY.md)를 참고하세요.

## 소스 구성

- `app/`: 본체, 기능별 소스, 회귀 테스트, OCR 실행 자산.
- `installer/`: 설치·업데이트·제거 프로그램과 소유 프로세스 관리.
- `scripts/`: 통합 배포, 패키징, 소스 재빌드 검증.
- 과거 회수 이력은 `app/SOURCE_PROVENANCE.txt`에 보존합니다. 해당 이력의 과거 버전 표기는 현재 기능 설명이 아닙니다.
